package registry_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/registry"
)

func TestEncodeRegistryPath(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{input: "lodash", want: "lodash"},
		{input: "@types/node", want: "@types%2fnode"},
		{input: "@babel/core", want: "@babel%2fcore"},
		{input: "  @types/node  ", want: "@types%2fnode"},
		{input: "  express  ", want: "express"},
		{input: "", want: ""},
		{input: "   ", want: ""},
		{input: "pkg with space", want: "pkg%20with%20space"},
	}

	for _, tc := range tests {
		if got := registry.EncodeRegistryPath(tc.input); got != tc.want {
			t.Errorf("EncodeRegistryPath(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestDefaultBinName(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{input: "@scope/pkg", want: "pkg"},
		{input: "pkg", want: "pkg"},
		{input: "  @scope/my-cli  ", want: "my-cli"},
		{input: "  cowsay  ", want: "cowsay"},
		{input: "", want: ""},
		{input: "@scope-without-slash", want: "@scope-without-slash"},
	}

	for _, tc := range tests {
		if got := registry.DefaultBinName(tc.input); got != tc.want {
			t.Errorf("DefaultBinName(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestDistEffectiveIntegrity(t *testing.T) {
	// 20-byte SHA-1 hex digest: "0123456789abcdef0123456789abcdef01234567"
	sampleHexLower := "0123456789abcdef0123456789abcdef01234567"
	sampleHexUpper := strings.ToUpper(sampleHexLower)
	rawSHA1, err := hex.DecodeString(sampleHexLower)
	if err != nil {
		t.Fatalf("hex.DecodeString failed: %v", err)
	}
	wantSHA1SRI := "sha1-" + base64.StdEncoding.EncodeToString(rawSHA1)

	tests := []struct {
		name string
		dist registry.Dist
		want string
	}{
		{
			name: "SRI preferred over shasum",
			dist: registry.Dist{
				Integrity: "  sha512-preferred==  ",
				Shasum:    sampleHexLower,
			},
			want: "sha512-preferred==",
		},
		{
			name: "SRI only",
			dist: registry.Dist{
				Integrity: "sha512-abcdef==",
			},
			want: "sha512-abcdef==",
		},
		{
			name: "40-hex lowercase SHA-1 fallback",
			dist: registry.Dist{
				Shasum: sampleHexLower,
			},
			want: wantSHA1SRI,
		},
		{
			name: "40-hex uppercase SHA-1 fallback with whitespace",
			dist: registry.Dist{
				Shasum: "  " + sampleHexUpper + "\n",
			},
			want: wantSHA1SRI,
		},
		{
			name: "both empty",
			dist: registry.Dist{},
			want: "",
		},
		{
			name: "invalid non-hex shasum",
			dist: registry.Dist{
				Shasum: "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz",
			},
			want: "",
		},
		{
			name: "shasum too short (38 hex chars)",
			dist: registry.Dist{
				Shasum: sampleHexLower[:38],
			},
			want: "",
		},
		{
			name: "shasum odd length (39 hex chars)",
			dist: registry.Dist{
				Shasum: sampleHexLower[:39],
			},
			want: "",
		},
		{
			name: "shasum too long (42 hex chars)",
			dist: registry.Dist{
				Shasum: sampleHexLower + "ab",
			},
			want: "",
		},
		{
			name: "shasum 64 hex chars (SHA-256 length, not SHA-1)",
			dist: registry.Dist{
				Shasum: sampleHexLower + "0123456789abcdef01234567",
			},
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.dist.EffectiveIntegrity(); got != tc.want {
				t.Errorf("EffectiveIntegrity() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestVersionMetaUnmarshalJSON(t *testing.T) {
	tests := []struct {
		name     string
		rawJSON  string
		wantBin  map[string]string
		wantDeps map[string]string
		wantErr  bool
	}{
		{
			name:    "bin as string unscoped",
			rawJSON: `{"name":"cowsay","version":"1.6.0","bin":"./cli.js"}`,
			wantBin: map[string]string{"cowsay": "./cli.js"},
		},
		{
			name:    "bin as string scoped",
			rawJSON: `{"name":"@biomejs/biome","version":"1.9.0","bin":"bin/biome"}`,
			wantBin: map[string]string{"biome": "bin/biome"},
		},
		{
			name:    "bin as object",
			rawJSON: `{"name":"typescript","version":"5.7.2","bin":{"tsc":"bin/tsc","tsserver":"bin/tsserver"}}`,
			wantBin: map[string]string{"tsc": "bin/tsc", "tsserver": "bin/tsserver"},
		},
		{
			name:    "bin as object strips blank keys and values",
			rawJSON: `{"name":"tool","version":"1.0.0","bin":{"":"./x","blank":"   ","ok":" ./ok.js "}}`,
			wantBin: map[string]string{"ok": "./ok.js"},
		},
		{
			name:    "bin as empty object",
			rawJSON: `{"name":"tool","version":"1.0.0","bin":{}}`,
			wantBin: nil,
		},
		{
			name:    "bin as null",
			rawJSON: `{"name":"tool","version":"1.0.0","bin":null}`,
			wantBin: nil,
		},
		{
			name:    "bin as empty string",
			rawJSON: `{"name":"tool","version":"1.0.0","bin":""}`,
			wantBin: nil,
		},
		{
			name:    "bin as whitespace string",
			rawJSON: `{"name":"tool","version":"1.0.0","bin":"   "}`,
			wantBin: nil,
		},
		{
			name:    "bin as empty array",
			rawJSON: `{"name":"tool","version":"1.0.0","bin":[]}`,
			wantBin: nil,
		},
		{
			name:    "bin omitted",
			rawJSON: `{"name":"tool","version":"1.0.0"}`,
			wantBin: nil,
		},
		{
			name:    "bin as non-empty array errors",
			rawJSON: `{"name":"tool","version":"1.0.0","bin":["./cli.js"]}`,
			wantErr: true,
		},
		{
			name:    "bin as number errors",
			rawJSON: `{"name":"tool","version":"1.0.0","bin":123}`,
			wantErr: true,
		},
		{
			name:     "dependencies as object",
			rawJSON:  `{"name":"express","version":"4.21.2","dependencies":{"accepts":"~1.3.8"}}`,
			wantDeps: map[string]string{"accepts": "~1.3.8"},
		},
		{
			name:     "dependencies as empty array",
			rawJSON:  `{"name":"legacy","version":"1.0.0","dependencies":[]}`,
			wantDeps: nil,
		},
		{
			name:     "dependencies as null",
			rawJSON:  `{"name":"legacy","version":"1.0.0","dependencies":null}`,
			wantDeps: nil,
		},
		{
			name:    "dependencies as non-empty array errors",
			rawJSON: `{"name":"bad","version":"1.0.0","dependencies":["foo"]}`,
			wantErr: true,
		},
		{
			name:    "null version meta",
			rawJSON: `null`,
			wantBin: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var vm registry.VersionMeta
			err := json.Unmarshal([]byte(tc.rawJSON), &vm)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("json.Unmarshal expected error, got nil (vm=%+v)", vm)
				}
				return
			}
			if err != nil {
				t.Fatalf("json.Unmarshal failed: %v", err)
			}
			if !reflect.DeepEqual(vm.Bin, tc.wantBin) {
				t.Errorf("vm.Bin = %#v, want %#v", vm.Bin, tc.wantBin)
			}
			if !reflect.DeepEqual(vm.Dependencies, tc.wantDeps) {
				t.Errorf("vm.Dependencies = %#v, want %#v", vm.Dependencies, tc.wantDeps)
			}
		})
	}
}

func TestPackageMetaFallbackNameWhenOmitted(t *testing.T) {
	t.Run("PackageMeta unmarshal inherits top-level name for version and string bin", func(t *testing.T) {
		raw := `{
			"name": "@scope/my-tool",
			"dist-tags": {"latest": "1.0.0"},
			"versions": {
				"1.0.0": {
					"version": "1.0.0",
					"bin": "./bin/run.js",
					"dist": {"tarball": "https://example.invalid/my-tool-1.0.0.tgz"}
				}
			}
		}`
		var meta registry.PackageMeta
		if err := json.Unmarshal([]byte(raw), &meta); err != nil {
			t.Fatalf("json.Unmarshal(PackageMeta) failed: %v", err)
		}
		vm, ok := meta.Versions["1.0.0"]
		if !ok {
			t.Fatalf("missing version 1.0.0")
		}
		if vm.Name != "@scope/my-tool" {
			t.Errorf("vm.Name = %q, want %q", vm.Name, "@scope/my-tool")
		}
		wantBin := map[string]string{"my-tool": "./bin/run.js"}
		if !reflect.DeepEqual(vm.Bin, wantBin) {
			t.Errorf("vm.Bin = %#v, want %#v", vm.Bin, wantBin)
		}
	})

	t.Run("PackageMeta unmarshal without any name drops empty bin key", func(t *testing.T) {
		raw := `{
			"versions": {
				"1.0.0": {
					"version": "1.0.0",
					"bin": "./bin/run.js"
				}
			}
		}`
		var meta registry.PackageMeta
		if err := json.Unmarshal([]byte(raw), &meta); err != nil {
			t.Fatalf("json.Unmarshal(PackageMeta) failed: %v", err)
		}
		vm := meta.Versions["1.0.0"]
		if vm.Bin != nil {
			t.Errorf("vm.Bin = %#v, want nil when no name can be resolved", vm.Bin)
		}
	})

	t.Run("FetchPackageMeta supplies requested name when top-level and version name omitted", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			if r.Header.Get("If-None-Match") == `"omit-v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			if n > 1 && r.Header.Get("If-None-Match") == `"omit-scoped-v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}

			w.Header().Set("Content-Type", "application/json")
			if r.URL.EscapedPath() == "/@scope%2fmy-cli" {
				w.Header().Set("ETag", `"omit-scoped-v1"`)
			} else {
				w.Header().Set("ETag", `"omit-v1"`)
			}
			// Neither top-level "name" nor version "name" is present!
			_, _ = w.Write([]byte(`{
				"dist-tags": {"latest": "1.0.0"},
				"versions": {
					"1.0.0": {
						"version": "1.0.0",
						"bin": "./cli.js",
						"dist": {"tarball": "https://example.invalid/pkg-1.0.0.tgz"}
					}
				}
			}`))
		}))
		defer srv.Close()

		client := registry.NewClient(srv.URL, t.TempDir())
		ctx := context.Background()

		// Scoped package: fallback name "@scope/my-cli" -> DefaultBinName "my-cli".
		for attempt := 1; attempt <= 2; attempt++ {
			meta, err := client.FetchPackageMeta(ctx, "@scope/my-cli")
			if err != nil {
				t.Fatalf("attempt %d FetchPackageMeta(@scope/my-cli) failed: %v", attempt, err)
			}
			if meta.Name != "@scope/my-cli" {
				t.Errorf("attempt %d meta.Name = %q, want %q", attempt, meta.Name, "@scope/my-cli")
			}
			vm := meta.Versions["1.0.0"]
			if vm.Name != "@scope/my-cli" {
				t.Errorf("attempt %d vm.Name = %q, want %q", attempt, vm.Name, "@scope/my-cli")
			}
			wantBin := map[string]string{"my-cli": "./cli.js"}
			if !reflect.DeepEqual(vm.Bin, wantBin) {
				t.Errorf("attempt %d vm.Bin = %#v, want %#v", attempt, vm.Bin, wantBin)
			}
		}

		// Unscoped package: fallback name "plain-cli" -> DefaultBinName "plain-cli".
		meta, err := client.FetchPackageMeta(ctx, "plain-cli")
		if err != nil {
			t.Fatalf("FetchPackageMeta(plain-cli) failed: %v", err)
		}
		if meta.Name != "plain-cli" {
			t.Errorf("meta.Name = %q, want %q", meta.Name, "plain-cli")
		}
		vm := meta.Versions["1.0.0"]
		if vm.Name != "plain-cli" {
			t.Errorf("vm.Name = %q, want %q", vm.Name, "plain-cli")
		}
		if want := map[string]string{"plain-cli": "./cli.js"}; !reflect.DeepEqual(vm.Bin, want) {
			t.Errorf("vm.Bin = %#v, want %#v", vm.Bin, want)
		}
	})
}

func TestClientFetchPackageMetaHeadersAndETagCaching(t *testing.T) {
	var (
		mu              sync.Mutex
		reqCount        int
		seenAccept      []string
		seenIfNoneMatch []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqCount++
		n := reqCount
		seenAccept = append(seenAccept, r.Header.Get("Accept"))
		seenIfNoneMatch = append(seenIfNoneMatch, r.Header.Get("If-None-Match"))
		mu.Unlock()

		switch n {
		case 1:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"etag-v1"`)
			_, _ = w.Write([]byte(`{
				"name": "lodash",
				"dist-tags": {"latest": "4.17.20"},
				"versions": {
					"4.17.20": {
						"name": "lodash",
						"version": "4.17.20",
						"dist": {"tarball": "https://example.invalid/lodash-4.17.20.tgz", "integrity": "sha512-v20"}
					}
				}
			}`))
		case 2:
			if r.Header.Get("If-None-Match") != `"etag-v1"` {
				t.Errorf("request 2 If-None-Match = %q, want %q", r.Header.Get("If-None-Match"), `"etag-v1"`)
			}
			w.Header().Set("ETag", `"etag-v2"`)
			w.WriteHeader(http.StatusNotModified)
		case 3:
			if r.Header.Get("If-None-Match") != `"etag-v2"` {
				t.Errorf("request 3 If-None-Match = %q, want %q", r.Header.Get("If-None-Match"), `"etag-v2"`)
			}
			// Return 200 without ETag; client should update JSON and clear stale .etag file.
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"name": "lodash",
				"dist-tags": {"latest": "4.17.21"},
				"versions": {
					"4.17.21": {
						"name": "lodash",
						"version": "4.17.21",
						"dist": {"tarball": "https://example.invalid/lodash-4.17.21.tgz", "integrity": "sha512-v21"}
					}
				}
			}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	client := registry.NewClient(srv.URL, cacheDir)
	ctx := context.Background()

	// 1st fetch: 200 OK + ETag v1.
	meta1, err := client.FetchPackageMeta(ctx, "lodash")
	if err != nil {
		t.Fatalf("1st FetchPackageMeta failed: %v", err)
	}
	if meta1.DistTags["latest"] != "4.17.20" {
		t.Errorf("meta1 latest = %q, want 4.17.20", meta1.DistTags["latest"])
	}
	etagBytes, err := os.ReadFile(filepath.Join(cacheDir, "lodash.etag"))
	if err != nil {
		t.Fatalf("expected lodash.etag cache file: %v", err)
	}
	if string(etagBytes) != `"etag-v1"` {
		t.Errorf("cached etag = %q, want %q", string(etagBytes), `"etag-v1"`)
	}

	// 2nd fetch: sends If-None-Match: "etag-v1", receives 304 + updated ETag "etag-v2".
	meta2, err := client.FetchPackageMeta(ctx, "lodash")
	if err != nil {
		t.Fatalf("2nd FetchPackageMeta (304) failed: %v", err)
	}
	if meta2.DistTags["latest"] != "4.17.20" {
		t.Errorf("meta2 latest = %q, want 4.17.20 from cache", meta2.DistTags["latest"])
	}

	// 3rd fetch: sends If-None-Match: "etag-v2", receives 200 with 4.17.21 and no ETag.
	meta3, err := client.FetchPackageMeta(ctx, "lodash")
	if err != nil {
		t.Fatalf("3rd FetchPackageMeta failed: %v", err)
	}
	if meta3.DistTags["latest"] != "4.17.21" {
		t.Errorf("meta3 latest = %q, want 4.17.21", meta3.DistTags["latest"])
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "lodash.etag")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected lodash.etag to be removed when server omits ETag, stat err = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if reqCount != 3 {
		t.Fatalf("reqCount = %d, want 3", reqCount)
	}
	for i, acc := range seenAccept {
		if acc != registry.AbbreviatedAcceptHeader {
			t.Errorf("request %d Accept = %q, want %q", i+1, acc, registry.AbbreviatedAcceptHeader)
		}
	}
	wantINM := []string{"", `"etag-v1"`, `"etag-v2"`}
	if !reflect.DeepEqual(seenIfNoneMatch, wantINM) {
		t.Errorf("seenIfNoneMatch = %#v, want %#v", seenIfNoneMatch, wantINM)
	}
}

func TestClientFetchPackageMetaNotFoundAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing-pkg":
			w.WriteHeader(http.StatusNotFound)
		case "/server-error":
			w.WriteHeader(http.StatusInternalServerError)
		case "/unexpected-304":
			w.WriteHeader(http.StatusNotModified)
		case "/bad-json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`not valid json`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := registry.NewClient(srv.URL, t.TempDir())
	ctx := context.Background()

	t.Run("404 wraps ErrPackageNotFound", func(t *testing.T) {
		_, err := client.FetchPackageMeta(ctx, "missing-pkg")
		if err == nil {
			t.Fatalf("expected error for 404, got nil")
		}
		if !errors.Is(err, registry.ErrPackageNotFound) {
			t.Errorf("error = %v, want wrapped ErrPackageNotFound", err)
		}
	})

	t.Run("500 returns error without ErrPackageNotFound", func(t *testing.T) {
		_, err := client.FetchPackageMeta(ctx, "server-error")
		if err == nil {
			t.Fatalf("expected error for 500, got nil")
		}
		if errors.Is(err, registry.ErrPackageNotFound) {
			t.Errorf("500 error should not wrap ErrPackageNotFound: %v", err)
		}
	})

	t.Run("304 without cache returns error", func(t *testing.T) {
		_, err := client.FetchPackageMeta(ctx, "unexpected-304")
		if err == nil {
			t.Fatalf("expected error for 304 without cache, got nil")
		}
	})

	t.Run("malformed JSON returns error", func(t *testing.T) {
		_, err := client.FetchPackageMeta(ctx, "bad-json")
		if err == nil {
			t.Fatalf("expected error for malformed JSON, got nil")
		}
	})

	t.Run("invalid arguments", func(t *testing.T) {
		var nilClient *registry.Client
		if _, err := nilClient.FetchPackageMeta(ctx, "lodash"); err == nil {
			t.Errorf("nil client expected error, got nil")
		}
		if _, err := client.FetchPackageMeta(ctx, "   "); err == nil {
			t.Errorf("empty package name expected error, got nil")
		}
		if _, err := client.FetchPackageMeta(ctx, ".."); err == nil {
			t.Errorf("invalid package name '..' expected error, got nil")
		}
		if _, err := client.FetchPackageMeta(ctx, "."); err == nil {
			t.Errorf("invalid package name '.' expected error, got nil")
		}
	})
}

func TestClientFetchPackageMetaStaleCacheFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"stale-v1"`)
		_, _ = w.Write([]byte(`{
			"name": "offline-pkg",
			"dist-tags": {"latest": "1.2.3"},
			"versions": {
				"1.2.3": {
					"name": "offline-pkg",
					"version": "1.2.3",
					"dist": {"tarball": "https://example.invalid/offline-pkg-1.2.3.tgz"}
				}
			}
		}`))
	}))

	cacheDir := t.TempDir()
	client := registry.NewClient(srv.URL, cacheDir)

	// Populate cache while server is up.
	meta1, err := client.FetchPackageMeta(context.Background(), "offline-pkg")
	if err != nil {
		srv.Close()
		t.Fatalf("initial FetchPackageMeta failed: %v", err)
	}
	if meta1.DistTags["latest"] != "1.2.3" {
		srv.Close()
		t.Fatalf("meta1 latest = %q, want 1.2.3", meta1.DistTags["latest"])
	}

	// Shut down server to trigger a transport error.
	srv.Close()

	// Cached package falls back cleanly to stale cache on transport error.
	meta2, err := client.FetchPackageMeta(context.Background(), "offline-pkg")
	if err != nil {
		t.Fatalf("FetchPackageMeta expected stale cache fallback on transport error, got err: %v", err)
	}
	if meta2.Name != "offline-pkg" || meta2.DistTags["latest"] != "1.2.3" {
		t.Errorf("stale fallback returned unexpected meta: %+v", meta2)
	}

	// Canceled context must still return an error even when cache exists.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.FetchPackageMeta(canceledCtx, "offline-pkg"); err == nil {
		t.Errorf("FetchPackageMeta with canceled ctx expected error, got nil")
	}

	// Uncached package must return an error on transport failure.
	if _, err := client.FetchPackageMeta(context.Background(), "never-cached"); err == nil {
		t.Errorf("FetchPackageMeta for uncached package expected error, got nil")
	}
}

func TestClientFetchPackageMetaConcurrent(t *testing.T) {
	const payload = `{
		"name": "concurrent-pkg",
		"dist-tags": {"latest": "3.0.0"},
		"versions": {
			"3.0.0": {
				"name": "concurrent-pkg",
				"version": "3.0.0",
				"dependencies": {"dep-a": "^1.0.0"},
				"dist": {"tarball": "https://example.invalid/concurrent-pkg-3.0.0.tgz", "integrity": "sha512-conc"}
			}
		}
	}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"conc-v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"conc-v1"`)
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	client := registry.NewClient(srv.URL, cacheDir)

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			meta, err := client.FetchPackageMeta(context.Background(), "concurrent-pkg")
			if err != nil {
				errs <- err
				return
			}
			if meta.Name != "concurrent-pkg" || meta.DistTags["latest"] != "3.0.0" {
				errs <- fmt.Errorf("unexpected meta: %+v", meta)
				return
			}
			vm, ok := meta.Versions["3.0.0"]
			if !ok || vm.Dist.Integrity != "sha512-conc" {
				errs <- fmt.Errorf("corrupted version meta: %+v", vm)
			}
		}()
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		t.Errorf("concurrent FetchPackageMeta error: %v", err)
	}

	// Ensure cached JSON file is intact and no leftover temp files remain.
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatalf("ReadDir(cacheDir) failed: %v", err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Errorf("leftover temp file in cacheDir: %s", e.Name())
		}
	}

	rawCache, err := os.ReadFile(filepath.Join(cacheDir, "concurrent-pkg.json"))
	if err != nil {
		t.Fatalf("ReadFile(concurrent-pkg.json) failed: %v", err)
	}
	var check registry.PackageMeta
	if err := json.Unmarshal(rawCache, &check); err != nil {
		t.Fatalf("cached JSON is corrupted: %v", err)
	}
	if check.Name != "concurrent-pkg" {
		t.Errorf("cached check.Name = %q, want concurrent-pkg", check.Name)
	}
}

func TestClientFetchPackageMetaScopedURL(t *testing.T) {
	var (
		gotEscapedPath string
		gotRequestURI  string
		gotAccept      string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotEscapedPath = r.URL.EscapedPath()
		gotRequestURI = r.RequestURI
		gotAccept = r.Header.Get("Accept")

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"types-node-v1"`)
		_, _ = w.Write([]byte(`{
			"name": "@types/node",
			"dist-tags": {"latest": "22.10.0"},
			"versions": {
				"22.10.0": {
					"name": "@types/node",
					"version": "22.10.0",
					"dist": {"tarball": "https://example.invalid/node-22.10.0.tgz"}
				}
			}
		}`))
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	client := registry.NewClient(srv.URL, cacheDir)

	meta, err := client.FetchPackageMeta(context.Background(), "@types/node")
	if err != nil {
		t.Fatalf("FetchPackageMeta(@types/node) failed: %v", err)
	}
	if meta.Name != "@types/node" {
		t.Errorf("meta.Name = %q, want @types/node", meta.Name)
	}
	if gotEscapedPath != "/@types%2fnode" {
		t.Errorf("request EscapedPath = %q, want %q", gotEscapedPath, "/@types%2fnode")
	}
	if gotRequestURI != "/@types%2fnode" {
		t.Errorf("request RequestURI = %q, want %q", gotRequestURI, "/@types%2fnode")
	}
	if gotAccept != registry.AbbreviatedAcceptHeader {
		t.Errorf("Accept = %q, want %q", gotAccept, registry.AbbreviatedAcceptHeader)
	}

	// Verify cache uses filesystem-safe encoded name (@types+node).
	encoded := config.EncodePackageName("@types/node")
	if _, err := os.Stat(filepath.Join(cacheDir, encoded+".json")); err != nil {
		t.Errorf("expected scoped JSON cache file %s.json: %v", encoded, err)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, encoded+".etag")); err != nil {
		t.Errorf("expected scoped ETag cache file %s.etag: %v", encoded, err)
	}
}

func TestClientDownloadTarball(t *testing.T) {
	payload := bytes.Repeat([]byte("npm-tarball-payload-chunk-"), 2048)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.tgz":
			w.Header().Set("Content-Type", "application/gzip")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		case "/fail-500.tgz":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("internal server error"))
		case "/truncated.tgz":
			// Declare larger Content-Length than written and abruptly close connection.
			w.Header().Set("Content-Length", "100000")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("partial-data-before-disconnect"))
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := registry.NewClient(srv.URL, t.TempDir())
	ctx := context.Background()

	t.Run("streams file cleanly and creates parent dirs", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "nested", "dir", "pkg.tgz")
		if err := client.DownloadTarball(ctx, srv.URL+"/ok.tgz", dest); err != nil {
			t.Fatalf("DownloadTarball failed: %v", err)
		}
		got, err := os.ReadFile(dest)
		if err != nil {
			t.Fatalf("ReadFile(dest) failed: %v", err)
		}
		if !bytes.Equal(got, payload) {
			t.Errorf("downloaded payload length = %d, want %d (content mismatch)", len(got), len(payload))
		}
	})

	t.Run("HTTP 500 returns error and leaves no partial file", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "fail500.tgz")
		err := client.DownloadTarball(ctx, srv.URL+"/fail-500.tgz", dest)
		if err == nil {
			t.Fatalf("DownloadTarball on HTTP 500 expected error, got nil")
		}
		if _, statErr := os.Stat(dest); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected no file at %s after HTTP 500, stat err = %v", dest, statErr)
		}
	})

	t.Run("mid-stream disconnect removes partial file", func(t *testing.T) {
		dest := filepath.Join(t.TempDir(), "truncated.tgz")
		err := client.DownloadTarball(ctx, srv.URL+"/truncated.tgz", dest)
		if err == nil {
			t.Fatalf("DownloadTarball on truncated stream expected error, got nil")
		}
		if _, statErr := os.Stat(dest); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("expected partial file %s to be removed after stream error, stat err = %v", dest, statErr)
		}
	})

	t.Run("validation errors", func(t *testing.T) {
		var nilClient *registry.Client
		if err := nilClient.DownloadTarball(ctx, srv.URL+"/ok.tgz", filepath.Join(t.TempDir(), "a.tgz")); err == nil {
			t.Errorf("nil client expected error, got nil")
		}
		if err := client.DownloadTarball(ctx, "", filepath.Join(t.TempDir(), "a.tgz")); err == nil {
			t.Errorf("empty URL expected error, got nil")
		}
		if err := client.DownloadTarball(ctx, srv.URL+"/ok.tgz", "   "); err == nil {
			t.Errorf("empty destPath expected error, got nil")
		}
	})
}
