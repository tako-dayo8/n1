package selfupdate_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/selfupdate"
	"github.com/tako-dayo8/n1/internal/shim"
)

// --- Archive & Checksum Test Helpers ---

type tarEntry struct {
	Name     string
	Body     []byte
	Typeflag byte
	Linkname string
	Mode     int64
}

func buildTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, e := range entries {
		mode := e.Mode
		if mode == 0 {
			mode = 0o755
		}
		tf := e.Typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		hdr := &tar.Header{
			Name:     e.Name,
			Mode:     mode,
			Size:     int64(len(e.Body)),
			Typeflag: tf,
			Linkname: e.Linkname,
			ModTime:  time.Unix(1700000000, 0),
		}
		if tf != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %q: %v", e.Name, err)
		}
		if tf == tar.TypeReg && len(e.Body) > 0 {
			if _, err := tw.Write(e.Body); err != nil {
				t.Fatalf("write tar body %q: %v", e.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("close gzip writer: %v", err)
	}
	return buf.Bytes()
}

type zipEntry struct {
	Name string
	Body []byte
	Mode os.FileMode
}

func buildZip(t *testing.T, entries []zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		fh := &zip.FileHeader{
			Name:   e.Name,
			Method: zip.Deflate,
		}
		if e.Mode != 0 {
			fh.SetMode(e.Mode)
		} else {
			fh.SetMode(0o755)
		}
		w, err := zw.CreateHeader(fh)
		if err != nil {
			t.Fatalf("create zip header %q: %v", e.Name, err)
		}
		if len(e.Body) > 0 {
			if _, err := w.Write(e.Body); err != nil {
				t.Fatalf("write zip body %q: %v", e.Name, err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	return buf.Bytes()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func archiveNameFor(ver string, p selfupdate.Platform) string {
	ver = strings.TrimPrefix(ver, "v")
	if p.GOOS == "windows" {
		return fmt.Sprintf("n1_%s_%s_%s.zip", ver, p.GOOS, p.GOARCH)
	}
	return fmt.Sprintf("n1_%s_%s_%s.tar.gz", ver, p.GOOS, p.GOARCH)
}

func buildReleaseArchive(t *testing.T, p selfupdate.Platform, payload []byte) []byte {
	t.Helper()
	if p.GOOS == "windows" {
		return buildZip(t, []zipEntry{
			{Name: "README.md", Body: []byte("n1 readme\n"), Mode: 0o644},
			{Name: "n1.exe", Body: payload, Mode: 0o755},
		})
	}
	return buildTarGz(t, []tarEntry{
		{Name: "README.md", Body: []byte("n1 readme\n"), Mode: 0o644},
		{Name: "n1", Body: payload, Mode: 0o755},
	})
}

func newTestConfig(t *testing.T, baseURL string) *config.Config {
	t.Helper()
	home := t.TempDir()
	cfg := &config.Config{
		Home:           home,
		NodeMirror:     config.DefaultNodeMirror,
		Registry:       config.DefaultRegistry,
		ReleaseBaseURL: baseURL,
	}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatalf("EnsureDirs: %v", err)
	}
	return cfg
}

func writeFakeBinary(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, content, 0o755); err != nil {
		t.Fatalf("write fake binary %s: %v", path, err)
	}
}

func assertSamePath(t *testing.T, got, want string) {
	t.Helper()
	gotEval, err := filepath.EvalSymlinks(got)
	if err != nil {
		gotEval = filepath.Clean(got)
	}
	wantEval, err := filepath.EvalSymlinks(want)
	if err != nil {
		wantEval = filepath.Clean(want)
	}
	if runtime.GOOS == "windows" {
		if !strings.EqualFold(gotEval, wantEval) {
			t.Errorf("ExecutablePath = %q (eval %q), want %q (eval %q)", got, gotEval, want, wantEval)
		}
		return
	}
	if gotEval != wantEval {
		t.Errorf("ExecutablePath = %q (eval %q), want %q (eval %q)", got, gotEval, want, wantEval)
	}
}

func assertTmpDirClean(t *testing.T, cfg *config.Config) {
	t.Helper()
	entries, err := os.ReadDir(cfg.TmpDir())
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("readdir tmp dir: %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("expected TmpDir to be clean, found leftover entries: %v", names)
	}
}

func hostExeName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

// mockReleaseServer serves release redirects, SHA256SUMS.txt, and archives in a -race-safe way.
type mockReleaseServer struct {
	srv          *httptest.Server
	baseURL      string
	latestHits   atomic.Int64
	downloadHits atomic.Int64
	checksumHits atomic.Int64
}

func newMockReleaseServer(t *testing.T, handler func(baseURL string, s *mockReleaseServer) http.HandlerFunc) *mockReleaseServer {
	t.Helper()
	m := &mockReleaseServer{}
	srv := httptest.NewUnstartedServer(nil)
	m.srv = srv
	// Listener is already bound before Start(), so this URL is immutable and race-free.
	m.baseURL = "http://" + srv.Listener.Addr().String()
	srv.Config.Handler = handler(m.baseURL, m)
	srv.Start()
	t.Cleanup(srv.Close)
	return m
}

func newStandardReleaseServer(t *testing.T, latestTag string, files map[string][]byte) *mockReleaseServer {
	t.Helper()
	// Copy map so it is completely immutable after server starts.
	immutableFiles := make(map[string][]byte, len(files))
	for k, v := range files {
		cp := make([]byte, len(v))
		copy(cp, v)
		immutableFiles[k] = cp
	}
	return newMockReleaseServer(t, func(baseURL string, s *mockReleaseServer) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/releases/latest" {
				s.latestHits.Add(1)
				http.Redirect(w, r, "/releases/tag/"+latestTag, http.StatusFound)
				return
			}
			if strings.HasPrefix(r.URL.Path, "/releases/tag/") {
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "release page")
				return
			}
			if data, ok := immutableFiles[r.URL.Path]; ok {
				if strings.HasSuffix(r.URL.Path, "SHA256SUMS.txt") {
					s.checksumHits.Add(1)
				} else {
					s.downloadHits.Add(1)
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(data)
				return
			}
			http.NotFound(w, r)
		}
	})
}

// --- Tests ---

func TestCurrentPlatform(t *testing.T) {
	p := selfupdate.CurrentPlatform()
	if p.GOOS != runtime.GOOS || p.GOARCH != runtime.GOARCH {
		t.Fatalf("CurrentPlatform() = %+v, want {%s %s}", p, runtime.GOOS, runtime.GOARCH)
	}
}

func TestLatestRedirectResolution(t *testing.T) {
	tests := []struct {
		name          string
		targetVersion string
		setupHandler  func(baseURL string) http.HandlerFunc
		wantVersion   string
		wantErr       bool
		wantErrIs     error
	}{
		{
			name:          "relative redirect to /tag/v0.2.0",
			targetVersion: "",
			setupHandler: func(_ string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/releases/latest":
						http.Redirect(w, r, "/releases/tag/v0.2.0", http.StatusFound)
					case "/releases/tag/v0.2.0":
						w.WriteHeader(http.StatusOK)
					default:
						http.NotFound(w, r)
					}
				}
			},
			wantVersion: "0.2.0",
		},
		{
			name:          "explicit latest keyword case-insensitive",
			targetVersion: "LATEST",
			setupHandler: func(_ string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/releases/latest":
						http.Redirect(w, r, "/releases/tag/v0.3.1", http.StatusFound)
					case "/releases/tag/v0.3.1":
						w.WriteHeader(http.StatusOK)
					default:
						http.NotFound(w, r)
					}
				}
			},
			wantVersion: "0.3.1",
		},
		{
			name:          "full URL redirect with query and fragment",
			targetVersion: "latest",
			setupHandler: func(baseURL string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/releases/latest":
						w.Header().Set("Location", baseURL+"/releases/tag/v1.4.2?ref=cli#assets")
						w.WriteHeader(http.StatusFound)
					case "/releases/tag/v1.4.2":
						w.WriteHeader(http.StatusOK)
					default:
						http.NotFound(w, r)
					}
				}
			},
			wantVersion: "1.4.2",
		},
		{
			name:          "multi-hop redirect chain",
			targetVersion: "",
			setupHandler: func(baseURL string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/releases/latest":
						http.Redirect(w, r, "/redirect/step1", http.StatusMovedPermanently)
					case "/redirect/step1":
						http.Redirect(w, r, baseURL+"/releases/tag/v2.0.0-rc.1", http.StatusTemporaryRedirect)
					case "/releases/tag/v2.0.0-rc.1":
						w.WriteHeader(http.StatusOK)
					default:
						http.NotFound(w, r)
					}
				}
			},
			wantVersion: "2.0.0-rc.1",
		},
		{
			name:          "redirect missing /tag/ returns error",
			targetVersion: "",
			setupHandler: func(_ string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/releases/latest":
						http.Redirect(w, r, "/releases/overview", http.StatusFound)
					case "/releases/overview":
						w.WriteHeader(http.StatusOK)
					default:
						http.NotFound(w, r)
					}
				}
			},
			wantErr: true,
		},
		{
			name:          "no redirect 200 OK without /tag/ returns error",
			targetVersion: "",
			setupHandler: func(_ string) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, "not redirected")
				}
			},
			wantErr: true,
		},
		{
			name:          "404 on /latest returns error",
			targetVersion: "",
			setupHandler: func(_ string) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					http.NotFound(w, nil)
				}
			},
			wantErr: true,
		},
		{
			name:          "redirect to invalid tag version fails validation",
			targetVersion: "",
			setupHandler: func(_ string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/releases/latest" {
						http.Redirect(w, r, "/releases/tag/not-a-semver", http.StatusFound)
						return
					}
					w.WriteHeader(http.StatusOK)
				}
			},
			wantErr:   true,
			wantErrIs: selfupdate.ErrInvalidVersion,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := newMockReleaseServer(t, func(baseURL string, _ *mockReleaseServer) http.HandlerFunc {
				return tc.setupHandler(baseURL)
			})
			cfg := newTestConfig(t, srv.baseURL+"/releases")
			mgr := selfupdate.NewManager(cfg)
			mgr.Client = srv.srv.Client()
			mgr.Platform = selfupdate.Platform{GOOS: "linux", GOARCH: "amd64"}

			res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
				CurrentVersion: "0.1.0",
				TargetVersion:  tc.targetVersion,
				CheckOnly:      true,
			})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (res=%+v)", res)
				}
				if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
					t.Errorf("err = %v, want errors.Is(..., %v)", err, tc.wantErrIs)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.TargetVersion != tc.wantVersion {
				t.Errorf("TargetVersion = %q, want %q", res.TargetVersion, tc.wantVersion)
			}
			if !res.CheckOnly || res.Upgraded || res.AlreadyLatest {
				t.Errorf("unexpected flags: %+v", res)
			}
		})
	}
}

func TestExplicitVersionValidation(t *testing.T) {
	validCases := []struct {
		input string
		want  string
	}{
		{input: "0.2.0", want: "0.2.0"},
		{input: "v0.2.0", want: "0.2.0"},
		{input: "0.2.0-rc.1", want: "0.2.0-rc.1"},
		{input: "v1.2.3-beta.2", want: "1.2.3-beta.2"},
		{input: "10.20.30-alpha-1.0", want: "10.20.30-alpha-1.0"},
	}

	for _, tc := range validCases {
		t.Run("valid_"+tc.input, func(t *testing.T) {
			var hits atomic.Int64
			srv := newMockReleaseServer(t, func(_ string, _ *mockReleaseServer) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					hits.Add(1)
					http.NotFound(w, nil)
				}
			})
			cfg := newTestConfig(t, srv.baseURL+"/releases")
			mgr := selfupdate.NewManager(cfg)
			mgr.Client = srv.srv.Client()
			mgr.Platform = selfupdate.Platform{GOOS: "linux", GOARCH: "amd64"}

			res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
				CurrentVersion: "0.1.0",
				TargetVersion:  tc.input,
				CheckOnly:      true,
			})
			if err != nil {
				t.Fatalf("Upgrade(%q) unexpected error: %v", tc.input, err)
			}
			if res.TargetVersion != tc.want {
				t.Errorf("TargetVersion = %q, want %q", res.TargetVersion, tc.want)
			}
			if hits.Load() != 0 {
				t.Errorf("expected 0 HTTP requests for explicit version with CheckOnly, got %d", hits.Load())
			}
		})
	}

	invalidCases := []string{
		"../0.2.0",
		"0.2.0/../../etc/passwd",
		"v../evil",
		"0.2",
		"0.2.0.1",
		"abc",
		"v",
		"vv0.2.0",
		"0.2.0+build.1",
		"0.2.0;rm -rf /",
		"0.2.0?foo=bar",
		"0.2.0#frag",
		"0.2.0/sub",
		`0.2.0\sub`,
		"0.2.0-",
	}

	for _, invalid := range invalidCases {
		t.Run("invalid_"+invalid, func(t *testing.T) {
			var hits atomic.Int64
			srv := newMockReleaseServer(t, func(_ string, _ *mockReleaseServer) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					hits.Add(1)
					w.WriteHeader(http.StatusInternalServerError)
				}
			})
			cfg := newTestConfig(t, srv.baseURL+"/releases")
			mgr := selfupdate.NewManager(cfg)
			mgr.Client = srv.srv.Client()
			mgr.Platform = selfupdate.Platform{GOOS: "linux", GOARCH: "amd64"}

			_, err := mgr.Upgrade(context.Background(), selfupdate.Options{
				CurrentVersion: "0.1.0",
				TargetVersion:  invalid,
				CheckOnly:      true,
			})
			if !errors.Is(err, selfupdate.ErrInvalidVersion) {
				t.Errorf("Upgrade(%q) err = %v, want ErrInvalidVersion", invalid, err)
			}
			if hits.Load() != 0 {
				t.Errorf("expected 0 HTTP requests for invalid version %q, got %d", invalid, hits.Load())
			}
		})
	}
}

func TestAlreadyUpToDateSkipsDownload(t *testing.T) {
	cases := []struct {
		name       string
		currentVer string
		targetVer  string
		checkOnly  bool
	}{
		{name: "without v prefix explicit", currentVer: "0.2.0", targetVer: "0.2.0"},
		{name: "current with v prefix explicit without", currentVer: "v0.2.0", targetVer: "0.2.0"},
		{name: "current without v prefix explicit with", currentVer: "0.2.0", targetVer: "v0.2.0"},
		{name: "both with v prefix", currentVer: "v0.2.0", targetVer: "v0.2.0"},
		{name: "latest redirect matches current with v", currentVer: "v0.2.0", targetVer: ""},
		{name: "latest redirect matches current without v", currentVer: "0.2.0", targetVer: "latest"},
		{name: "already latest with CheckOnly", currentVer: "v0.2.0", targetVer: "0.2.0", checkOnly: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newStandardReleaseServer(t, "v0.2.0", nil)
			cfg := newTestConfig(t, srv.baseURL+"/releases")
			exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
			origContent := []byte("original-binary-0.2.0")
			writeFakeBinary(t, exePath, origContent)

			mgr := selfupdate.NewManager(cfg)
			mgr.Client = srv.srv.Client()
			mgr.Platform = selfupdate.Platform{GOOS: "linux", GOARCH: "amd64"}

			res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
				CurrentVersion: tc.currentVer,
				TargetVersion:  tc.targetVer,
				ExecutablePath: exePath,
				CheckOnly:      tc.checkOnly,
				SyncShims:      true,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !res.AlreadyLatest {
				t.Errorf("AlreadyLatest = false, want true")
			}
			if res.Upgraded {
				t.Errorf("Upgraded = true, want false")
			}
			if res.CurrentVersion != "0.2.0" || res.TargetVersion != "0.2.0" {
				t.Errorf("versions = (%q, %q), want (0.2.0, 0.2.0)", res.CurrentVersion, res.TargetVersion)
			}
			if srv.downloadHits.Load() != 0 || srv.checksumHits.Load() != 0 {
				t.Errorf("expected no archive/checksum download when already up to date (dl=%d, sum=%d)",
					srv.downloadHits.Load(), srv.checksumHits.Load())
			}
			wantLatestHits := int64(0)
			if tc.targetVer == "" || strings.EqualFold(tc.targetVer, "latest") {
				wantLatestHits = 1
			}
			if srv.latestHits.Load() != wantLatestHits {
				t.Errorf("latestHits = %d, want %d", srv.latestHits.Load(), wantLatestHits)
			}
			got, err := os.ReadFile(exePath)
			if err != nil {
				t.Fatalf("read binary: %v", err)
			}
			if !bytes.Equal(got, origContent) {
				t.Errorf("binary was modified unexpectedly")
			}
		})
	}
}

func TestCheckOnlyUpgradeAndDowngrade(t *testing.T) {
	cases := []struct {
		name       string
		currentVer string
		targetVer  string
		wantCur    string
		wantTarget string
	}{
		{
			name:       "upgrade available via latest",
			currentVer: "v0.1.0",
			targetVer:  "",
			wantCur:    "0.1.0",
			wantTarget: "0.2.0",
		},
		{
			name:       "upgrade available explicit",
			currentVer: "0.1.0",
			targetVer:  "v0.2.0",
			wantCur:    "0.1.0",
			wantTarget: "0.2.0",
		},
		{
			name:       "downgrade target explicit",
			currentVer: "v0.3.0",
			targetVer:  "0.2.0",
			wantCur:    "0.3.0",
			wantTarget: "0.2.0",
		},
		{
			name:       "dev build upgrade check",
			currentVer: "dev",
			targetVer:  "0.2.0",
			wantCur:    "dev",
			wantTarget: "0.2.0",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newStandardReleaseServer(t, "v0.2.0", nil)
			cfg := newTestConfig(t, srv.baseURL+"/releases")
			exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
			origContent := []byte("original-binary")
			writeFakeBinary(t, exePath, origContent)

			mgr := selfupdate.NewManager(cfg)
			mgr.Client = srv.srv.Client()
			mgr.Platform = selfupdate.Platform{GOOS: "linux", GOARCH: "amd64"}

			res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
				CurrentVersion: tc.currentVer,
				TargetVersion:  tc.targetVer,
				ExecutablePath: exePath,
				CheckOnly:      true,
				SyncShims:      true,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !res.CheckOnly {
				t.Errorf("CheckOnly = false, want true")
			}
			if res.Upgraded {
				t.Errorf("Upgraded = true, want false")
			}
			if res.AlreadyLatest {
				t.Errorf("AlreadyLatest = true, want false")
			}
			if res.CurrentVersion != tc.wantCur || res.TargetVersion != tc.wantTarget {
				t.Errorf("versions = (%q, %q), want (%q, %q)", res.CurrentVersion, res.TargetVersion, tc.wantCur, tc.wantTarget)
			}
			if srv.downloadHits.Load() != 0 || srv.checksumHits.Load() != 0 {
				t.Errorf("expected no archive/checksum download in CheckOnly mode (dl=%d, sum=%d)",
					srv.downloadHits.Load(), srv.checksumHits.Load())
			}
			got, err := os.ReadFile(exePath)
			if err != nil {
				t.Fatalf("read binary: %v", err)
			}
			if !bytes.Equal(got, origContent) {
				t.Errorf("binary was modified in CheckOnly mode")
			}
		})
	}
}

func TestPlatformSupport(t *testing.T) {
	unsupported := []selfupdate.Platform{
		{GOOS: "freebsd", GOARCH: "amd64"},
		{GOOS: "linux", GOARCH: "386"},
		{GOOS: "linux", GOARCH: "riscv64"},
		{GOOS: "darwin", GOARCH: "386"},
		{GOOS: "windows", GOARCH: "386"},
		{GOOS: "plan9", GOARCH: "amd64"},
		{GOOS: "solaris", GOARCH: "amd64"},
	}

	for _, p := range unsupported {
		t.Run("unsupported_"+p.GOOS+"_"+p.GOARCH, func(t *testing.T) {
			cfg := newTestConfig(t, "http://127.0.0.1:1/releases")
			exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
			writeFakeBinary(t, exePath, []byte("old"))

			mgr := selfupdate.NewManager(cfg)
			mgr.Platform = p

			_, err := mgr.Upgrade(context.Background(), selfupdate.Options{
				CurrentVersion: "0.1.0",
				TargetVersion:  "0.2.0",
				ExecutablePath: exePath,
			})
			if !errors.Is(err, selfupdate.ErrUnsupportedPlatform) {
				t.Errorf("Platform %+v err = %v, want ErrUnsupportedPlatform", p, err)
			}
		})
	}

	supported := []selfupdate.Platform{
		{GOOS: "linux", GOARCH: "amd64"},
		{GOOS: "linux", GOARCH: "arm64"},
		{GOOS: "darwin", GOARCH: "amd64"},
		{GOOS: "darwin", GOARCH: "arm64"},
		{GOOS: "windows", GOARCH: "amd64"},
		{GOOS: "windows", GOARCH: "arm64"},
	}

	for _, p := range supported {
		t.Run("supported_"+p.GOOS+"_"+p.GOARCH, func(t *testing.T) {
			newPayload := []byte("new-binary-for-" + p.GOOS + "-" + p.GOARCH)
			archive := buildReleaseArchive(t, p, newPayload)
			archName := archiveNameFor("0.2.0", p)
			sums := fmt.Sprintf("%s  %s\n", sha256Hex(archive), archName)

			srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
				"/releases/download/v0.2.0/" + archName:    archive,
				"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
			})
			cfg := newTestConfig(t, srv.baseURL+"/releases")
			exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
			writeFakeBinary(t, exePath, []byte("old-binary"))

			mgr := selfupdate.NewManager(cfg)
			mgr.Client = srv.srv.Client()
			mgr.Platform = p

			res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
				CurrentVersion: "0.1.0",
				TargetVersion:  "0.2.0",
				ExecutablePath: exePath,
				SyncShims:      false,
			})
			if err != nil {
				t.Fatalf("Platform %+v unexpected error: %v", p, err)
			}
			if !res.Upgraded {
				t.Errorf("Upgraded = false, want true")
			}
			got, err := os.ReadFile(exePath)
			if err != nil {
				t.Fatalf("read replaced binary: %v", err)
			}
			if !bytes.Equal(got, newPayload) {
				t.Errorf("replaced binary content = %q, want %q", got, newPayload)
			}
			assertTmpDirClean(t, cfg)
		})
	}
}

func TestFullUpgradeTarGzAndZipAndCurrentOS(t *testing.T) {
	cases := []struct {
		name          string
		platform      selfupdate.Platform
		targetVersion string // empty exercises /latest redirect
		trailingSlash bool
		nilClient     bool
		zeroPlatform  bool
	}{
		{
			name:          "unix tar.gz via latest redirect",
			platform:      selfupdate.Platform{GOOS: "linux", GOARCH: "amd64"},
			targetVersion: "",
			trailingSlash: true,
		},
		{
			name:          "windows zip extraction via platform override",
			platform:      selfupdate.Platform{GOOS: "windows", GOARCH: "amd64"},
			targetVersion: "v0.2.0",
		},
		{
			name:          "current OS default manager with nil client and zero platform",
			platform:      selfupdate.CurrentPlatform(),
			targetVersion: "0.2.0",
			nilClient:     true,
			zeroPlatform:  true,
		},
		{
			name:          "explicit downgrade replaces binary",
			platform:      selfupdate.Platform{GOOS: "linux", GOARCH: "amd64"},
			targetVersion: "0.2.0",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			curVer := "v0.1.0"
			wantCur := "0.1.0"
			if tc.name == "explicit downgrade replaces binary" {
				curVer = "v0.3.0"
				wantCur = "0.3.0"
			}
			newPayload := []byte("#!/bin/sh\necho n1 v0.2.0 (" + tc.name + ")\n")
			archive := buildReleaseArchive(t, tc.platform, newPayload)
			archName := archiveNameFor("0.2.0", tc.platform)
			sums := fmt.Sprintf("%s  %s\n", sha256Hex(archive), archName)

			srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
				"/releases/download/v0.2.0/" + archName:    archive,
				"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
			})

			baseURL := srv.baseURL + "/releases"
			if tc.trailingSlash {
				baseURL += "/"
			}
			cfg := newTestConfig(t, baseURL)
			exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
			writeFakeBinary(t, exePath, []byte("old-binary-"+wantCur))

			var progress bytes.Buffer
			mgr := &selfupdate.Manager{
				Config:         cfg,
				ProgressWriter: &progress,
			}
			if !tc.nilClient {
				mgr.Client = srv.srv.Client()
			}
			if !tc.zeroPlatform {
				mgr.Platform = tc.platform
			}

			res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
				CurrentVersion: curVer,
				TargetVersion:  tc.targetVersion,
				ExecutablePath: exePath,
				SyncShims:      false,
			})
			if err != nil {
				t.Fatalf("Upgrade failed: %v", err)
			}
			if !res.Upgraded || res.AlreadyLatest || res.CheckOnly {
				t.Errorf("unexpected result flags: %+v", res)
			}
			if res.CurrentVersion != wantCur || res.TargetVersion != "0.2.0" {
				t.Errorf("versions = (%q, %q), want (%q, 0.2.0)", res.CurrentVersion, res.TargetVersion, wantCur)
			}
			assertSamePath(t, res.ExecutablePath, exePath)

			got, err := os.ReadFile(exePath)
			if err != nil {
				t.Fatalf("read upgraded binary: %v", err)
			}
			if !bytes.Equal(got, newPayload) {
				t.Errorf("binary content = %q, want %q", got, newPayload)
			}
			if runtime.GOOS != "windows" {
				info, err := os.Stat(exePath)
				if err != nil {
					t.Fatalf("stat upgraded binary: %v", err)
				}
				if info.Mode().Perm()&0o111 == 0 {
					t.Errorf("upgraded binary mode = %o, expected executable bits set", info.Mode().Perm())
				}
			}
			if progress.Len() == 0 {
				t.Errorf("expected non-empty progress output on ProgressWriter")
			}
			assertTmpDirClean(t, cfg)
		})
	}
}

func TestSHA256Verification(t *testing.T) {
	plat := selfupdate.Platform{GOOS: "linux", GOARCH: "amd64"}
	archName := archiveNameFor("0.2.0", plat)
	newPayload := []byte("verified-new-binary-0.2.0")
	archive := buildReleaseArchive(t, plat, newPayload)
	validHash := sha256Hex(archive)
	otherHash := sha256Hex([]byte("other-platform-archive"))

	t.Run("valid checksum with CRLF, star prefix, blank lines, and uppercase hex", func(t *testing.T) {
		sums := fmt.Sprintf(
			"\r\n# release checksums\r\n%s  n1_0.2.0_darwin_arm64.tar.gz\r\nnot-a-valid-line\r\n%s *%s\r\n%s  n1_0.2.0_windows_amd64.zip\r\n",
			otherHash, strings.ToUpper(validHash), archName, otherHash,
		)
		srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
			"/releases/download/v0.2.0/" + archName:    archive,
			"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
		})
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
		writeFakeBinary(t, exePath, []byte("old-binary"))

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.Upgraded {
			t.Errorf("Upgraded = false, want true")
		}
		got, err := os.ReadFile(exePath)
		if err != nil {
			t.Fatalf("read binary: %v", err)
		}
		if !bytes.Equal(got, newPayload) {
			t.Errorf("binary content = %q, want %q", got, newPayload)
		}
		assertTmpDirClean(t, cfg)
	})

	t.Run("malformed checksum line for target archive returns ErrChecksumNotFound", func(t *testing.T) {
		// Non-hex digest must not be accepted as a valid entry.
		sums := fmt.Sprintf("zzzz%s  %s\n", strings.Repeat("0", 60), archName)
		srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
			"/releases/download/v0.2.0/" + archName:    archive,
			"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
		})
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
		origContent := []byte("untouched-original-binary")
		writeFakeBinary(t, exePath, origContent)

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		_, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
		})
		if !errors.Is(err, selfupdate.ErrChecksumNotFound) {
			t.Fatalf("err = %v, want ErrChecksumNotFound", err)
		}
		got, err := os.ReadFile(exePath)
		if err != nil {
			t.Fatalf("read binary: %v", err)
		}
		if !bytes.Equal(got, origContent) {
			t.Errorf("original binary was modified after malformed checksum entry")
		}
		assertTmpDirClean(t, cfg)
	})

	t.Run("checksum mismatch leaves original binary untouched", func(t *testing.T) {
		wrongHash := strings.Repeat("a", 64)
		if wrongHash == validHash {
			wrongHash = strings.Repeat("b", 64)
		}
		sums := fmt.Sprintf("%s  %s\n", wrongHash, archName)

		srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
			"/releases/download/v0.2.0/" + archName:    archive,
			"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
		})
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
		origContent := []byte("untouched-original-binary")
		writeFakeBinary(t, exePath, origContent)

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		_, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
		})
		if !errors.Is(err, selfupdate.ErrChecksumMismatch) {
			t.Fatalf("err = %v, want ErrChecksumMismatch", err)
		}
		got, err := os.ReadFile(exePath)
		if err != nil {
			t.Fatalf("read binary: %v", err)
		}
		if !bytes.Equal(got, origContent) {
			t.Errorf("original binary was modified after checksum mismatch: got %q, want %q", got, origContent)
		}
		assertTmpDirClean(t, cfg)
	})

	t.Run("missing archive entry returns ErrChecksumNotFound", func(t *testing.T) {
		sums := fmt.Sprintf("%s  n1_0.2.0_darwin_arm64.tar.gz\n", otherHash)

		srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
			"/releases/download/v0.2.0/" + archName:    archive,
			"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
		})
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
		origContent := []byte("untouched-original-binary")
		writeFakeBinary(t, exePath, origContent)

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		_, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
		})
		if !errors.Is(err, selfupdate.ErrChecksumNotFound) {
			t.Fatalf("err = %v, want ErrChecksumNotFound", err)
		}
		got, err := os.ReadFile(exePath)
		if err != nil {
			t.Fatalf("read binary: %v", err)
		}
		if !bytes.Equal(got, origContent) {
			t.Errorf("original binary was modified after ErrChecksumNotFound")
		}
		assertTmpDirClean(t, cfg)
	})

	t.Run("missing SHA256SUMS.txt HTTP 404 returns error", func(t *testing.T) {
		srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
			"/releases/download/v0.2.0/" + archName: archive,
		})
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
		origContent := []byte("untouched-original-binary")
		writeFakeBinary(t, exePath, origContent)

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		_, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
		})
		if err == nil {
			t.Fatalf("expected error when SHA256SUMS.txt returns 404, got nil")
		}
		got, err := os.ReadFile(exePath)
		if err != nil {
			t.Fatalf("read binary: %v", err)
		}
		if !bytes.Equal(got, origContent) {
			t.Errorf("original binary was modified after 404")
		}
		assertTmpDirClean(t, cfg)
	})

	t.Run("missing archive HTTP 404 returns error and preserves binary", func(t *testing.T) {
		sums := fmt.Sprintf("%s  %s\n", validHash, archName)
		srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
			"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
		})
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
		origContent := []byte("untouched-original-binary")
		writeFakeBinary(t, exePath, origContent)

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		_, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
		})
		if err == nil {
			t.Fatalf("expected error when archive returns 404, got nil")
		}
		got, err := os.ReadFile(exePath)
		if err != nil {
			t.Fatalf("read binary: %v", err)
		}
		if !bytes.Equal(got, origContent) {
			t.Errorf("original binary was modified after archive 404")
		}
		assertTmpDirClean(t, cfg)
	})
}

func TestArchiveSecurityTarGz(t *testing.T) {
	plat := selfupdate.Platform{GOOS: "linux", GOARCH: "amd64"}
	archName := archiveNameFor("0.2.0", plat)

	cases := []struct {
		name    string
		entries []tarEntry
	}{
		{
			name: "zip slip relative parent traversal alongside valid binary",
			entries: []tarEntry{
				{Name: "../evil", Body: []byte("pwned")},
				{Name: "n1", Body: []byte("valid-n1")},
			},
		},
		{
			name: "zip slip nested parent traversal",
			entries: []tarEntry{
				{Name: "a/../../evil", Body: []byte("pwned")},
				{Name: "n1", Body: []byte("valid-n1")},
			},
		},
		{
			name: "absolute path entry",
			entries: []tarEntry{
				{Name: "/tmp/evil-n1-test", Body: []byte("pwned")},
				{Name: "n1", Body: []byte("valid-n1")},
			},
		},
		{
			name: "symlink entry as binary",
			entries: []tarEntry{
				{Name: "n1", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
			},
		},
		{
			name: "symlink entry alongside binary",
			entries: []tarEntry{
				{Name: "evil-link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
				{Name: "n1", Body: []byte("valid-n1")},
			},
		},
		{
			name: "hardlink entry as binary",
			entries: []tarEntry{
				{Name: "n1", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"},
			},
		},
		{
			name: "nested binary not at root is not accepted",
			entries: []tarEntry{
				{Name: "subdir/n1", Body: []byte("nested-n1")},
			},
		},
		{
			name: "zip slip trailing entry after valid binary",
			entries: []tarEntry{
				{Name: "n1", Body: []byte("valid-n1")},
				{Name: "../evil", Body: []byte("pwned")},
			},
		},
		{
			name: "windows drive letter path entry",
			entries: []tarEntry{
				{Name: `C:\evil`, Body: []byte("pwned")},
				{Name: "n1", Body: []byte("valid-n1")},
			},
		},
		{
			name: "symlink entry trailing after valid binary",
			entries: []tarEntry{
				{Name: "n1", Body: []byte("valid-n1")},
				{Name: "evil-link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
			},
		},
		{
			name: "directory entry named n1",
			entries: []tarEntry{
				{Name: "n1", Typeflag: tar.TypeDir, Mode: 0o755},
			},
		},
		{
			name: "missing binary in archive",
			entries: []tarEntry{
				{Name: "README.md", Body: []byte("just readme")},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			archive := buildTarGz(t, tc.entries)
			sums := fmt.Sprintf("%s  %s\n", sha256Hex(archive), archName)

			srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
				"/releases/download/v0.2.0/" + archName:    archive,
				"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
			})
			cfg := newTestConfig(t, srv.baseURL+"/releases")
			exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
			origContent := []byte("original-safe-binary")
			writeFakeBinary(t, exePath, origContent)

			mgr := selfupdate.NewManager(cfg)
			mgr.Client = srv.srv.Client()
			mgr.Platform = plat

			_, err := mgr.Upgrade(context.Background(), selfupdate.Options{
				CurrentVersion: "0.1.0",
				TargetVersion:  "0.2.0",
				ExecutablePath: exePath,
			})
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			got, err := os.ReadFile(exePath)
			if err != nil {
				t.Fatalf("read binary: %v", err)
			}
			if !bytes.Equal(got, origContent) {
				t.Errorf("original binary was modified on rejected tar.gz archive")
			}
			if _, statErr := os.Stat(filepath.Join(cfg.Home, "evil")); statErr == nil {
				t.Errorf("zip slip wrote file outside staging directory!")
			}
			assertTmpDirClean(t, cfg)
		})
	}

	t.Run("dot-slash root entry ./n1 is accepted", func(t *testing.T) {
		payload := []byte("dot-slash-n1-binary")
		archive := buildTarGz(t, []tarEntry{
			{Name: "./n1", Body: payload, Mode: 0o755},
		})
		sums := fmt.Sprintf("%s  %s\n", sha256Hex(archive), archName)
		srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
			"/releases/download/v0.2.0/" + archName:    archive,
			"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
		})
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
		writeFakeBinary(t, exePath, []byte("old"))

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
		})
		if err != nil {
			t.Fatalf("expected ./n1 tar.gz entry to succeed, got error: %v", err)
		}
		if !res.Upgraded {
			t.Errorf("Upgraded = false, want true")
		}
		got, err := os.ReadFile(exePath)
		if err != nil {
			t.Fatalf("read binary: %v", err)
		}
		if !bytes.Equal(got, payload) {
			t.Errorf("binary content = %q, want %q", got, payload)
		}
		assertTmpDirClean(t, cfg)
	})

	t.Run("corrupted gzip archive fails cleanly", func(t *testing.T) {
		corrupt := []byte("this is not a valid gzip stream")
		sums := fmt.Sprintf("%s  %s\n", sha256Hex(corrupt), archName)
		srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
			"/releases/download/v0.2.0/" + archName:    corrupt,
			"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
		})
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
		orig := []byte("original-binary")
		writeFakeBinary(t, exePath, orig)

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		if _, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
		}); err == nil {
			t.Fatalf("expected error for corrupted gzip archive, got nil")
		}
		got, err := os.ReadFile(exePath)
		if err != nil {
			t.Fatalf("read binary: %v", err)
		}
		if !bytes.Equal(got, orig) {
			t.Errorf("original binary modified after corrupt gzip")
		}
		assertTmpDirClean(t, cfg)
	})
}

func TestArchiveSecurityZip(t *testing.T) {
	plat := selfupdate.Platform{GOOS: "windows", GOARCH: "amd64"}
	archName := archiveNameFor("0.2.0", plat)

	cases := []struct {
		name    string
		entries []zipEntry
	}{
		{
			name: "zip slip relative parent traversal alongside valid binary",
			entries: []zipEntry{
				{Name: "../evil", Body: []byte("pwned")},
				{Name: "n1.exe", Body: []byte("valid-n1-exe")},
			},
		},
		{
			name: "zip slip backslash parent traversal",
			entries: []zipEntry{
				{Name: `..\evil`, Body: []byte("pwned")},
				{Name: "n1.exe", Body: []byte("valid-n1-exe")},
			},
		},
		{
			name: "absolute path entry",
			entries: []zipEntry{
				{Name: "/tmp/evil-n1-test", Body: []byte("pwned")},
				{Name: "n1.exe", Body: []byte("valid-n1-exe")},
			},
		},
		{
			name: "symlink entry as binary",
			entries: []zipEntry{
				{Name: "n1.exe", Body: []byte("/etc/passwd"), Mode: os.ModeSymlink | 0o777},
			},
		},
		{
			name: "symlink entry alongside binary",
			entries: []zipEntry{
				{Name: "evil-link", Body: []byte("/etc/passwd"), Mode: os.ModeSymlink | 0o777},
				{Name: "n1.exe", Body: []byte("valid-n1-exe")},
			},
		},
		{
			name: "nested binary not at root is not accepted",
			entries: []zipEntry{
				{Name: "subdir/n1.exe", Body: []byte("nested-n1-exe")},
			},
		},
		{
			name: "zip slip trailing entry after valid binary",
			entries: []zipEntry{
				{Name: "n1.exe", Body: []byte("valid-n1-exe")},
				{Name: "../evil", Body: []byte("pwned")},
			},
		},
		{
			name: "windows drive letter path entry",
			entries: []zipEntry{
				{Name: `C:/evil`, Body: []byte("pwned")},
				{Name: "n1.exe", Body: []byte("valid-n1-exe")},
			},
		},
		{
			name: "symlink entry trailing after valid binary",
			entries: []zipEntry{
				{Name: "n1.exe", Body: []byte("valid-n1-exe")},
				{Name: "evil-link", Body: []byte("/etc/passwd"), Mode: os.ModeSymlink | 0o777},
			},
		},
		{
			name: "directory entry named n1.exe",
			entries: []zipEntry{
				{Name: "n1.exe/", Mode: os.ModeDir | 0o755},
			},
		},
		{
			name: "missing binary in zip",
			entries: []zipEntry{
				{Name: "README.md", Body: []byte("just readme")},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			archive := buildZip(t, tc.entries)
			sums := fmt.Sprintf("%s  %s\n", sha256Hex(archive), archName)

			srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
				"/releases/download/v0.2.0/" + archName:    archive,
				"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
			})
			cfg := newTestConfig(t, srv.baseURL+"/releases")
			exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
			origContent := []byte("original-safe-binary")
			writeFakeBinary(t, exePath, origContent)

			mgr := selfupdate.NewManager(cfg)
			mgr.Client = srv.srv.Client()
			mgr.Platform = plat

			_, err := mgr.Upgrade(context.Background(), selfupdate.Options{
				CurrentVersion: "0.1.0",
				TargetVersion:  "0.2.0",
				ExecutablePath: exePath,
			})
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			got, err := os.ReadFile(exePath)
			if err != nil {
				t.Fatalf("read binary: %v", err)
			}
			if !bytes.Equal(got, origContent) {
				t.Errorf("original binary was modified on rejected zip archive")
			}
			if _, statErr := os.Stat(filepath.Join(cfg.Home, "evil")); statErr == nil {
				t.Errorf("zip slip wrote file outside staging directory!")
			}
			assertTmpDirClean(t, cfg)
		})
	}

	t.Run("dot-slash root entry ./n1.exe is accepted", func(t *testing.T) {
		payload := []byte("dot-slash-n1-exe-binary")
		archive := buildZip(t, []zipEntry{
			{Name: "./n1.exe", Body: payload, Mode: 0o755},
		})
		sums := fmt.Sprintf("%s  %s\n", sha256Hex(archive), archName)
		srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
			"/releases/download/v0.2.0/" + archName:    archive,
			"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
		})
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
		writeFakeBinary(t, exePath, []byte("old"))

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
		})
		if err != nil {
			t.Fatalf("expected ./n1.exe zip entry to succeed, got error: %v", err)
		}
		if !res.Upgraded {
			t.Errorf("Upgraded = false, want true")
		}
		got, err := os.ReadFile(exePath)
		if err != nil {
			t.Fatalf("read binary: %v", err)
		}
		if !bytes.Equal(got, payload) {
			t.Errorf("binary content = %q, want %q", got, payload)
		}
		assertTmpDirClean(t, cfg)
	})

	t.Run("corrupted zip archive fails cleanly", func(t *testing.T) {
		corrupt := []byte("this is not a valid zip archive")
		sums := fmt.Sprintf("%s  %s\n", sha256Hex(corrupt), archName)
		srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
			"/releases/download/v0.2.0/" + archName:    corrupt,
			"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
		})
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
		orig := []byte("original-binary")
		writeFakeBinary(t, exePath, orig)

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		if _, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
		}); err == nil {
			t.Fatalf("expected error for corrupted zip archive, got nil")
		}
		got, err := os.ReadFile(exePath)
		if err != nil {
			t.Fatalf("read binary: %v", err)
		}
		if !bytes.Equal(got, orig) {
			t.Errorf("original binary modified after corrupt zip")
		}
		assertTmpDirClean(t, cfg)
	})
}

func TestSymlinkExecutablePathResolvesRealBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}

	plat := selfupdate.Platform{GOOS: "linux", GOARCH: "amd64"}
	archName := archiveNameFor("0.2.0", plat)
	newPayload := []byte("upgraded-real-binary-0.2.0")
	archive := buildReleaseArchive(t, plat, newPayload)
	sums := fmt.Sprintf("%s  %s\n", sha256Hex(archive), archName)

	srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
		"/releases/download/v0.2.0/" + archName:    archive,
		"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
	})
	cfg := newTestConfig(t, srv.baseURL+"/releases")

	realDir := filepath.Join(t.TempDir(), "real")
	realExe := filepath.Join(realDir, "n1")
	writeFakeBinary(t, realExe, []byte("old-real-binary-0.1.0"))

	linkDir := filepath.Join(t.TempDir(), "links")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatalf("mkdir linkDir: %v", err)
	}
	linkPath := filepath.Join(linkDir, "n1-shim")
	if err := os.Symlink(realExe, linkPath); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	mgr := selfupdate.NewManager(cfg)
	mgr.Client = srv.srv.Client()
	mgr.Platform = plat

	res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
		CurrentVersion: "0.1.0",
		TargetVersion:  "0.2.0",
		ExecutablePath: linkPath,
		SyncShims:      false,
	})
	if err != nil {
		t.Fatalf("Upgrade via symlink failed: %v", err)
	}
	if !res.Upgraded {
		t.Fatalf("Upgraded = false, want true")
	}
	assertSamePath(t, res.ExecutablePath, realExe)

	// Verify symlink itself is still a symlink, not replaced with a regular file.
	linfo, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatalf("lstat symlink: %v", err)
	}
	if linfo.Mode()&os.ModeSymlink == 0 {
		t.Errorf("linkPath %s is no longer a symlink (mode=%v)", linkPath, linfo.Mode())
	}

	// Verify underlying real binary was atomically replaced.
	got, err := os.ReadFile(realExe)
	if err != nil {
		t.Fatalf("read real binary: %v", err)
	}
	if !bytes.Equal(got, newPayload) {
		t.Errorf("real binary content = %q, want %q", got, newPayload)
	}
}

func TestSyncShimsBehavior(t *testing.T) {
	plat := selfupdate.CurrentPlatform()
	archName := archiveNameFor("0.2.0", plat)
	newPayload := []byte("new-binary-with-shims-0.2.0")
	archive := buildReleaseArchive(t, plat, newPayload)
	sums := fmt.Sprintf("%s  %s\n", sha256Hex(archive), archName)

	setupServer := func(t *testing.T) *mockReleaseServer {
		t.Helper()
		return newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
			"/releases/download/v0.2.0/" + archName:    archive,
			"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
		})
	}

	t.Run("SyncShims true when exePath is inside BinDir creates and syncs shims", func(t *testing.T) {
		srv := setupServer(t)
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
		writeFakeBinary(t, exePath, []byte("old-binary-0.1.0"))

		// Pre-create stale shims (simulating hardlink/copy or old symlink).
		staleTarget := filepath.Join(t.TempDir(), hostExeName("stale-n1"))
		writeFakeBinary(t, staleTarget, []byte("stale-shim-content"))
		if _, err := shim.InstallShims(cfg.BinDir(), staleTarget); err != nil {
			t.Fatalf("install initial stale shims: %v", err)
		}

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
			SyncShims:      true,
		})
		if err != nil {
			t.Fatalf("Upgrade failed: %v", err)
		}
		if !res.ShimsSynced {
			t.Errorf("ShimsSynced = false, want true")
		}

		for _, name := range shim.ShimNames {
			shimPath := filepath.Join(cfg.BinDir(), hostExeName(name))
			got, err := os.ReadFile(shimPath)
			if err != nil {
				t.Fatalf("read synced shim %s: %v", shimPath, err)
			}
			if !bytes.Equal(got, newPayload) {
				t.Errorf("shim %s content = %q, want %q", name, got, newPayload)
			}
		}
	})

	t.Run("SyncShims true when exePath is outside BinDir but shims already exist", func(t *testing.T) {
		srv := setupServer(t)
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		outsideExe := filepath.Join(t.TempDir(), hostExeName("n1"))
		writeFakeBinary(t, outsideExe, []byte("old-outside-binary-0.1.0"))

		// Install shims pointing to stale binary inside cfg.BinDir().
		staleTarget := filepath.Join(t.TempDir(), hostExeName("old-n1"))
		writeFakeBinary(t, staleTarget, []byte("stale-target"))
		if _, err := shim.InstallShims(cfg.BinDir(), staleTarget); err != nil {
			t.Fatalf("install stale shims: %v", err)
		}

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: outsideExe,
			SyncShims:      true,
		})
		if err != nil {
			t.Fatalf("Upgrade failed: %v", err)
		}
		if !res.ShimsSynced {
			t.Errorf("ShimsSynced = false, want true when shims already exist in BinDir")
		}

		for _, name := range shim.ShimNames {
			shimPath := filepath.Join(cfg.BinDir(), hostExeName(name))
			got, err := os.ReadFile(shimPath)
			if err != nil {
				t.Fatalf("read synced shim %s: %v", shimPath, err)
			}
			if !bytes.Equal(got, newPayload) {
				t.Errorf("shim %s content = %q, want %q", name, got, newPayload)
			}
		}
	})

	t.Run("SyncShims true when exePath is outside BinDir and no shims exist does not create shims", func(t *testing.T) {
		srv := setupServer(t)
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		outsideExe := filepath.Join(t.TempDir(), hostExeName("n1"))
		writeFakeBinary(t, outsideExe, []byte("old-outside-binary-0.1.0"))

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: outsideExe,
			SyncShims:      true,
		})
		if err != nil {
			t.Fatalf("Upgrade failed: %v", err)
		}
		if res.ShimsSynced {
			t.Errorf("ShimsSynced = true, want false when exe is outside BinDir and no shims exist")
		}
		for _, name := range shim.ShimNames {
			shimPath := filepath.Join(cfg.BinDir(), hostExeName(name))
			if _, err := os.Lstat(shimPath); !os.IsNotExist(err) {
				t.Errorf("shim %s should not have been created (err=%v)", shimPath, err)
			}
		}
	})

	t.Run("SyncShims true when exePath is inside BinDir with no prior shims creates shims", func(t *testing.T) {
		srv := setupServer(t)
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
		writeFakeBinary(t, exePath, []byte("old-binary-0.1.0"))

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
			SyncShims:      true,
		})
		if err != nil {
			t.Fatalf("Upgrade failed: %v", err)
		}
		if !res.ShimsSynced {
			t.Errorf("ShimsSynced = false, want true")
		}
		for _, name := range shim.ShimNames {
			shimPath := filepath.Join(cfg.BinDir(), hostExeName(name))
			got, err := os.ReadFile(shimPath)
			if err != nil {
				t.Fatalf("read created shim %s: %v", shimPath, err)
			}
			if !bytes.Equal(got, newPayload) {
				t.Errorf("shim %s content = %q, want %q", name, got, newPayload)
			}
		}
	})

	t.Run("SyncShims true when BinDir does not exist and exePath is outside BinDir", func(t *testing.T) {
		srv := setupServer(t)
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		if err := os.RemoveAll(cfg.BinDir()); err != nil {
			t.Fatalf("remove BinDir: %v", err)
		}
		outsideExe := filepath.Join(t.TempDir(), hostExeName("n1"))
		writeFakeBinary(t, outsideExe, []byte("old-outside-binary-0.1.0"))

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: outsideExe,
			SyncShims:      true,
		})
		if err != nil {
			t.Fatalf("Upgrade failed: %v", err)
		}
		if res.ShimsSynced {
			t.Errorf("ShimsSynced = true, want false when BinDir does not exist")
		}
	})

	t.Run("SyncShims false leaves existing shims untouched", func(t *testing.T) {
		srv := setupServer(t)
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
		writeFakeBinary(t, exePath, []byte("old-binary-0.1.0"))

		staleContent := []byte("stale-shim-must-stay-untouched")
		staleTarget := filepath.Join(t.TempDir(), hostExeName("stale-n1"))
		writeFakeBinary(t, staleTarget, staleContent)
		if _, err := shim.InstallShims(cfg.BinDir(), staleTarget); err != nil {
			t.Fatalf("install stale shims: %v", err)
		}

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
			SyncShims:      false,
		})
		if err != nil {
			t.Fatalf("Upgrade failed: %v", err)
		}
		if res.ShimsSynced {
			t.Errorf("ShimsSynced = true, want false when SyncShims is false")
		}
		for _, name := range shim.ShimNames {
			shimPath := filepath.Join(cfg.BinDir(), hostExeName(name))
			got, err := os.ReadFile(shimPath)
			if err != nil {
				t.Fatalf("read shim %s: %v", shimPath, err)
			}
			if !bytes.Equal(got, staleContent) {
				t.Errorf("shim %s was modified despite SyncShims=false: got %q, want %q", name, got, staleContent)
			}
		}
	})
}

func TestContextCancellationAndConfigError(t *testing.T) {
	t.Run("canceled context aborts upgrade without modifying binary", func(t *testing.T) {
		plat := selfupdate.Platform{GOOS: "linux", GOARCH: "amd64"}
		srv := newStandardReleaseServer(t, "v0.2.0", nil)
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), hostExeName("n1"))
		origContent := []byte("original-binary")
		writeFakeBinary(t, exePath, origContent)

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		_, err := mgr.Upgrade(ctx, selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "",
			ExecutablePath: exePath,
		})
		if err == nil {
			t.Fatalf("expected error on canceled context, got nil")
		}
		got, err := os.ReadFile(exePath)
		if err != nil {
			t.Fatalf("read binary: %v", err)
		}
		if !bytes.Equal(got, origContent) {
			t.Errorf("binary was modified after context cancellation")
		}
	})

	t.Run("nil config returns error", func(t *testing.T) {
		mgr := &selfupdate.Manager{}
		_, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			CheckOnly:      true,
		})
		if err == nil {
			t.Fatalf("expected error for nil config, got nil")
		}
	})

	t.Run("invalid executable paths return error", func(t *testing.T) {
		plat := selfupdate.Platform{GOOS: "linux", GOARCH: "amd64"}
		archName := archiveNameFor("0.2.0", plat)
		archive := buildReleaseArchive(t, plat, []byte("new-binary"))
		sums := fmt.Sprintf("%s  %s\n", sha256Hex(archive), archName)

		srv := newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
			"/releases/download/v0.2.0/" + archName:    archive,
			"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
		})
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		// Directory path.
		dirPath := t.TempDir()
		if _, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: dirPath,
		}); err == nil {
			t.Errorf("expected error for directory ExecutablePath, got nil")
		}

		// Parent path is a regular file (cannot create directory or stage binary).
		parentFile := filepath.Join(t.TempDir(), "not-a-dir")
		writeFakeBinary(t, parentFile, []byte("file-not-dir"))
		invalidParentPath := filepath.Join(parentFile, hostExeName("n1"))
		if _, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: invalidParentPath,
		}); err == nil {
			t.Errorf("expected error for ExecutablePath whose parent is a file, got nil")
		}

		// Broken symlink (Unix).
		if runtime.GOOS != "windows" {
			brokenLink := filepath.Join(t.TempDir(), "broken-n1")
			if err := os.Symlink(filepath.Join(t.TempDir(), "missing-target"), brokenLink); err != nil {
				t.Fatalf("create broken symlink: %v", err)
			}
			if _, err := mgr.Upgrade(context.Background(), selfupdate.Options{
				CurrentVersion: "0.1.0",
				TargetVersion:  "0.2.0",
				ExecutablePath: brokenLink,
			}); err == nil {
				t.Errorf("expected error for broken symlink ExecutablePath, got nil")
			}
		}
		assertTmpDirClean(t, cfg)
	})
}

func TestPermissionGuidancePreDownload(t *testing.T) {
	plat := selfupdate.Platform{GOOS: "linux", GOARCH: "amd64"}
	newPayload := []byte("new-binary-0.2.0")
	archive := buildReleaseArchive(t, plat, newPayload)
	archName := archiveNameFor("0.2.0", plat)
	sums := fmt.Sprintf("%s  %s\n", sha256Hex(archive), archName)

	setupServer := func(t *testing.T) *mockReleaseServer {
		t.Helper()
		return newStandardReleaseServer(t, "v0.2.0", map[string][]byte{
			"/releases/download/v0.2.0/" + archName:    archive,
			"/releases/download/v0.2.0/SHA256SUMS.txt": []byte(sums),
		})
	}

	skipIfCannotEnforceReadOnlyDir := func(t *testing.T) {
		t.Helper()
		if runtime.GOOS == "windows" {
			t.Skip("POSIX directory permission modes are not enforced on Windows")
		}
		if os.Geteuid() == 0 {
			t.Skip("skipping read-only directory permission test when running as root")
		}
	}

	makeReadOnly := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatalf("chmod %s read-only: %v", dir, err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(dir, 0o755)
		})
	}

	t.Run("read-only target dir outside BinDir fails pre-download with sudo and BinDir guidance", func(t *testing.T) {
		skipIfCannotEnforceReadOnlyDir(t)

		srv := setupServer(t)
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		externalDir := filepath.Join(t.TempDir(), "usr-local-bin")
		exePath := filepath.Join(externalDir, "n1")
		origContent := []byte("old-binary-0.1.0")
		writeFakeBinary(t, exePath, origContent)
		makeReadOnly(t, externalDir)

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		_, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "",
			ExecutablePath: exePath,
			SyncShims:      true,
		})
		if err == nil {
			t.Fatalf("expected permission error, got nil")
		}
		if !errors.Is(err, os.ErrPermission) {
			t.Errorf("err = %v, want errors.Is(err, os.ErrPermission)", err)
		}
		if srv.checksumHits.Load() != 0 || srv.downloadHits.Load() != 0 {
			t.Errorf("expected 0 download requests before permission failure (checksum=%d, archive=%d)",
				srv.checksumHits.Load(), srv.downloadHits.Load())
		}
		if srv.latestHits.Load() != 1 {
			t.Errorf("latestHits = %d, want 1", srv.latestHits.Load())
		}
		errMsg := err.Error()
		if !strings.Contains(errMsg, "sudo n1 upgrade") {
			t.Errorf("error message %q should mention \"sudo n1 upgrade\"", errMsg)
		}
		if !strings.Contains(errMsg, cfg.BinDir()) {
			t.Errorf("error message %q should mention cfg.BinDir() (%q)", errMsg, cfg.BinDir())
		}
		got, readErr := os.ReadFile(exePath)
		if readErr != nil {
			t.Fatalf("read original binary: %v", readErr)
		}
		if !bytes.Equal(got, origContent) {
			t.Errorf("original binary was modified unexpectedly")
		}
		assertTmpDirClean(t, cfg)
	})

	t.Run("read-only target dir inside BinDir fails pre-download with directory permissions guidance", func(t *testing.T) {
		skipIfCannotEnforceReadOnlyDir(t)

		srv := setupServer(t)
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exePath := filepath.Join(cfg.BinDir(), "n1")
		origContent := []byte("old-binary-0.1.0")
		writeFakeBinary(t, exePath, origContent)
		makeReadOnly(t, cfg.BinDir())

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		_, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
			SyncShims:      true,
		})
		if err == nil {
			t.Fatalf("expected permission error, got nil")
		}
		if !errors.Is(err, os.ErrPermission) {
			t.Errorf("err = %v, want errors.Is(err, os.ErrPermission)", err)
		}
		if srv.checksumHits.Load() != 0 || srv.downloadHits.Load() != 0 {
			t.Errorf("expected 0 download requests before permission failure (checksum=%d, archive=%d)",
				srv.checksumHits.Load(), srv.downloadHits.Load())
		}
		errMsg := err.Error()
		if !strings.Contains(errMsg, "directory permissions") {
			t.Errorf("error message %q should mention directory permissions", errMsg)
		}
		if strings.Contains(errMsg, "install n1 into") {
			t.Errorf("error message %q should not tell user to reinstall into BinDir when binary is already inside BinDir", errMsg)
		}
		got, readErr := os.ReadFile(exePath)
		if readErr != nil {
			t.Fatalf("read original binary: %v", readErr)
		}
		if !bytes.Equal(got, origContent) {
			t.Errorf("original binary was modified unexpectedly")
		}
		assertTmpDirClean(t, cfg)
	})

	t.Run("symlink into read-only external dir fails pre-download", func(t *testing.T) {
		skipIfCannotEnforceReadOnlyDir(t)

		srv := setupServer(t)
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		externalDir := filepath.Join(t.TempDir(), "opt-bin")
		realExe := filepath.Join(externalDir, "n1")
		writeFakeBinary(t, realExe, []byte("old-binary-0.1.0"))

		linkDir := filepath.Join(t.TempDir(), "user-links")
		if err := os.MkdirAll(linkDir, 0o755); err != nil {
			t.Fatalf("mkdir linkDir: %v", err)
		}
		linkExe := filepath.Join(linkDir, "n1")
		if err := os.Symlink(realExe, linkExe); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		makeReadOnly(t, externalDir)

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		_, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: linkExe,
		})
		if err == nil {
			t.Fatalf("expected permission error for symlink target in read-only dir, got nil")
		}
		if !errors.Is(err, os.ErrPermission) {
			t.Errorf("err = %v, want errors.Is(err, os.ErrPermission)", err)
		}
		if srv.checksumHits.Load() != 0 || srv.downloadHits.Load() != 0 {
			t.Errorf("expected 0 download requests before permission failure (checksum=%d, archive=%d)",
				srv.checksumHits.Load(), srv.downloadHits.Load())
		}
		errMsg := err.Error()
		if !strings.Contains(errMsg, "sudo n1 upgrade") || !strings.Contains(errMsg, cfg.BinDir()) {
			t.Errorf("error message %q should mention sudo n1 upgrade and %q", errMsg, cfg.BinDir())
		}
	})

	t.Run("CheckOnly and AlreadyLatest succeed when target directory is read-only", func(t *testing.T) {
		skipIfCannotEnforceReadOnlyDir(t)

		locations := []struct {
			name   string
			exeFor func(t *testing.T, cfg *config.Config) (exePath, dir string)
		}{
			{
				name: "outside BinDir",
				exeFor: func(t *testing.T, _ *config.Config) (string, string) {
					dir := filepath.Join(t.TempDir(), "usr-local-bin")
					return filepath.Join(dir, "n1"), dir
				},
			},
			{
				name: "inside BinDir",
				exeFor: func(_ *testing.T, cfg *config.Config) (string, string) {
					return filepath.Join(cfg.BinDir(), "n1"), cfg.BinDir()
				},
			},
		}

		for _, loc := range locations {
			t.Run(loc.name, func(t *testing.T) {
				srv := setupServer(t)
				cfg := newTestConfig(t, srv.baseURL+"/releases")
				exePath, dir := loc.exeFor(t, cfg)
				writeFakeBinary(t, exePath, []byte("existing-binary"))
				makeReadOnly(t, dir)

				mgr := selfupdate.NewManager(cfg)
				mgr.Client = srv.srv.Client()
				mgr.Platform = plat

				checkRes, err := mgr.Upgrade(context.Background(), selfupdate.Options{
					CurrentVersion: "0.1.0",
					TargetVersion:  "",
					ExecutablePath: exePath,
					CheckOnly:      true,
				})
				if err != nil {
					t.Fatalf("CheckOnly failed on read-only dir: %v", err)
				}
				if !checkRes.CheckOnly || checkRes.Upgraded || checkRes.AlreadyLatest || checkRes.TargetVersion != "0.2.0" {
					t.Errorf("unexpected CheckOnly result: %+v", checkRes)
				}

				latestRes, err := mgr.Upgrade(context.Background(), selfupdate.Options{
					CurrentVersion: "0.2.0",
					TargetVersion:  "",
					ExecutablePath: exePath,
					CheckOnly:      false,
				})
				if err != nil {
					t.Fatalf("AlreadyLatest failed on read-only dir: %v", err)
				}
				if !latestRes.AlreadyLatest || latestRes.Upgraded || latestRes.TargetVersion != "0.2.0" {
					t.Errorf("unexpected AlreadyLatest result: %+v", latestRes)
				}

				if srv.checksumHits.Load() != 0 || srv.downloadHits.Load() != 0 {
					t.Errorf("expected 0 downloads for CheckOnly/AlreadyLatest (checksum=%d, archive=%d)",
						srv.checksumHits.Load(), srv.downloadHits.Load())
				}
			})
		}
	})

	t.Run("writable target dir cleans up permission probe file", func(t *testing.T) {
		srv := setupServer(t)
		cfg := newTestConfig(t, srv.baseURL+"/releases")
		exeDir := filepath.Join(t.TempDir(), "writable-bin")
		exePath := filepath.Join(exeDir, hostExeName("n1"))
		writeFakeBinary(t, exePath, []byte("old-binary-0.1.0"))

		mgr := selfupdate.NewManager(cfg)
		mgr.Client = srv.srv.Client()
		mgr.Platform = plat

		res, err := mgr.Upgrade(context.Background(), selfupdate.Options{
			CurrentVersion: "0.1.0",
			TargetVersion:  "0.2.0",
			ExecutablePath: exePath,
			SyncShims:      false,
		})
		if err != nil {
			t.Fatalf("Upgrade failed: %v", err)
		}
		if !res.Upgraded {
			t.Fatalf("Upgraded = false, want true")
		}

		entries, err := os.ReadDir(exeDir)
		if err != nil {
			t.Fatalf("readdir %s: %v", exeDir, err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".n1.permcheck-") {
				t.Errorf("leftover permission probe file found: %s", entry.Name())
			}
		}
		if len(entries) != 1 || entries[0].Name() != hostExeName("n1") {
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Errorf("unexpected entries in target dir %s: %v", exeDir, names)
		}
		assertTmpDirClean(t, cfg)
	})
}
