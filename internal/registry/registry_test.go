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

func TestVersionMetaUnmarshalOptionalAndPlatformFields(t *testing.T) {
	tests := []struct {
		name        string
		rawJSON     string
		wantOptDeps map[string]string
		wantOS      []string
		wantCPU     []string
		wantLibc    []string
		wantErr     bool
	}{
		{
			name:        "optionalDependencies as object",
			rawJSON:     `{"name":"esbuild","version":"0.28.2","optionalDependencies":{"@esbuild/linux-x64":"0.28.2","@esbuild/darwin-arm64":"0.28.2"}}`,
			wantOptDeps: map[string]string{"@esbuild/linux-x64": "0.28.2", "@esbuild/darwin-arm64": "0.28.2"},
		},
		{
			name:        "optionalDependencies as empty object",
			rawJSON:     `{"name":"esbuild","version":"0.28.2","optionalDependencies":{}}`,
			wantOptDeps: map[string]string{},
		},
		{
			name:        "optionalDependencies as null",
			rawJSON:     `{"name":"esbuild","version":"0.28.2","optionalDependencies":null}`,
			wantOptDeps: nil,
		},
		{
			name:        "optionalDependencies as empty array",
			rawJSON:     `{"name":"legacy","version":"1.0.0","optionalDependencies":[]}`,
			wantOptDeps: nil,
		},
		{
			name:        "optionalDependencies omitted",
			rawJSON:     `{"name":"plain","version":"1.0.0"}`,
			wantOptDeps: nil,
		},
		{
			name:    "optionalDependencies as non-empty array errors",
			rawJSON: `{"name":"bad","version":"1.0.0","optionalDependencies":["fsevents"]}`,
			wantErr: true,
		},
		{
			name:    "optionalDependencies as number errors",
			rawJSON: `{"name":"bad","version":"1.0.0","optionalDependencies":42}`,
			wantErr: true,
		},
		{
			name:     "os cpu libc as arrays",
			rawJSON:  `{"name":"@rollup/rollup-linux-x64-musl","version":"4.70.2","os":["linux","!win32"],"cpu":["x64","arm64"],"libc":["musl","glibc"]}`,
			wantOS:   []string{"linux", "!win32"},
			wantCPU:  []string{"x64", "arm64"},
			wantLibc: []string{"musl", "glibc"},
		},
		{
			name:     "os cpu libc as single strings",
			rawJSON:  `{"name":"@rollup/rollup-linux-x64-musl","version":"4.70.2","os":"linux","cpu":"x64","libc":"musl"}`,
			wantOS:   []string{"linux"},
			wantCPU:  []string{"x64"},
			wantLibc: []string{"musl"},
		},
		{
			name:     "os cpu libc as null",
			rawJSON:  `{"name":"pkg","version":"1.0.0","os":null,"cpu":null,"libc":null}`,
			wantOS:   nil,
			wantCPU:  nil,
			wantLibc: nil,
		},
		{
			name:     "os cpu libc omitted",
			rawJSON:  `{"name":"pkg","version":"1.0.0"}`,
			wantOS:   nil,
			wantCPU:  nil,
			wantLibc: nil,
		},
		{
			name:     "os cpu libc as empty or whitespace strings normalize to nil",
			rawJSON:  `{"name":"pkg","version":"1.0.0","os":"","cpu":"   ","libc":"\t\n "}`,
			wantOS:   nil,
			wantCPU:  nil,
			wantLibc: nil,
		},
		{
			name:     "os cpu libc as empty arrays normalize to nil",
			rawJSON:  `{"name":"pkg","version":"1.0.0","os":[],"cpu":[],"libc":[]}`,
			wantOS:   nil,
			wantCPU:  nil,
			wantLibc: nil,
		},
		{
			name:     "os cpu libc trim whitespace and drop empty array items",
			rawJSON:  `{"name":"pkg","version":"1.0.0","os":["  linux ","","   ","\t!darwin\n"],"cpu":["  x64  "],"libc":["","   "]}`,
			wantOS:   []string{"linux", "!darwin"},
			wantCPU:  []string{"x64"},
			wantLibc: nil,
		},
		{
			name:     "single string trims surrounding whitespace",
			rawJSON:  `{"name":"pkg","version":"1.0.0","os":"  darwin  ","cpu":"\tarm64\n","libc":" glibc "}`,
			wantOS:   []string{"darwin"},
			wantCPU:  []string{"arm64"},
			wantLibc: []string{"glibc"},
		},
		{
			name:    "os as number errors",
			rawJSON: `{"name":"pkg","version":"1.0.0","os":123}`,
			wantErr: true,
		},
		{
			name:    "cpu as object errors",
			rawJSON: `{"name":"pkg","version":"1.0.0","cpu":{"arch":"x64"}}`,
			wantErr: true,
		},
		{
			name:    "libc as boolean errors",
			rawJSON: `{"name":"pkg","version":"1.0.0","libc":true}`,
			wantErr: true,
		},
		{
			name:    "os array with non-string element errors",
			rawJSON: `{"name":"pkg","version":"1.0.0","os":["linux",123]}`,
			wantErr: true,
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
			if !reflect.DeepEqual(vm.OptionalDependencies, tc.wantOptDeps) {
				t.Errorf("vm.OptionalDependencies = %#v, want %#v", vm.OptionalDependencies, tc.wantOptDeps)
			}
			if !reflect.DeepEqual(vm.OS, tc.wantOS) {
				t.Errorf("vm.OS = %#v, want %#v", vm.OS, tc.wantOS)
			}
			if !reflect.DeepEqual(vm.CPU, tc.wantCPU) {
				t.Errorf("vm.CPU = %#v, want %#v", vm.CPU, tc.wantCPU)
			}
			if !reflect.DeepEqual(vm.Libc, tc.wantLibc) {
				t.Errorf("vm.Libc = %#v, want %#v", vm.Libc, tc.wantLibc)
			}
		})
	}

	t.Run("PackageMeta unmarshal preserves optionalDependencies and platform constraints", func(t *testing.T) {
		raw := `{
			"name": "esbuild",
			"dist-tags": {"latest": "0.28.2"},
			"versions": {
				"0.28.2": {
					"name": "esbuild",
					"version": "0.28.2",
					"optionalDependencies": {"@esbuild/linux-x64": "0.28.2"},
					"os": ["linux"],
					"cpu": "x64",
					"libc": ["glibc"],
					"dist": {"tarball": "https://example.invalid/esbuild-0.28.2.tgz"}
				}
			}
		}`
		var meta registry.PackageMeta
		if err := json.Unmarshal([]byte(raw), &meta); err != nil {
			t.Fatalf("json.Unmarshal(PackageMeta) failed: %v", err)
		}
		vm := meta.Versions["0.28.2"]
		if !reflect.DeepEqual(vm.OptionalDependencies, map[string]string{"@esbuild/linux-x64": "0.28.2"}) {
			t.Errorf("vm.OptionalDependencies = %#v", vm.OptionalDependencies)
		}
		if !reflect.DeepEqual(vm.OS, []string{"linux"}) {
			t.Errorf("vm.OS = %#v, want [linux]", vm.OS)
		}
		if !reflect.DeepEqual(vm.CPU, []string{"x64"}) {
			t.Errorf("vm.CPU = %#v, want [x64]", vm.CPU)
		}
		if !reflect.DeepEqual(vm.Libc, []string{"glibc"}) {
			t.Errorf("vm.Libc = %#v, want [glibc]", vm.Libc)
		}
	})
}

func TestClientFetchVersionMeta(t *testing.T) {
	t.Run("unscoped and scoped requests send abbreviated Accept and decode full manifest", func(t *testing.T) {
		var (
			mu          sync.Mutex
			seenPaths   []string
			seenURIs    []string
			seenAccepts []string
		)

		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seenPaths = append(seenPaths, r.URL.EscapedPath())
			seenURIs = append(seenURIs, r.RequestURI)
			seenAccepts = append(seenAccepts, r.Header.Get("Accept"))
			mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			switch r.URL.EscapedPath() {
			case "/esbuild/0.28.2":
				_, _ = w.Write([]byte(`{
					"name": "esbuild",
					"version": "0.28.2",
					"dependencies": {"helper": "^1.0.0"},
					"optionalDependencies": {"@esbuild/linux-x64": "0.28.2", "@esbuild/darwin-arm64": "0.28.2"},
					"os": ["linux", "darwin", "win32"],
					"cpu": ["x64", "arm64"],
					"bin": {"esbuild": "bin/esbuild"},
					"dist": {
						"tarball": "https://registry.npmjs.org/esbuild/-/esbuild-0.28.2.tgz",
						"shasum": "0123456789abcdef0123456789abcdef01234567",
						"integrity": "sha512-esbuild=="
					}
				}`))
			case "/@rollup%2frollup-linux-x64-musl/4.70.2":
				_, _ = w.Write([]byte(`{
					"name": "@rollup/rollup-linux-x64-musl",
					"version": "4.70.2",
					"os": ["linux"],
					"cpu": ["x64"],
					"libc": ["musl"],
					"optionalDependencies": [],
					"bin": "./rollup.node",
					"dist": {
						"tarball": "https://registry.npmjs.org/@rollup/rollup-linux-x64-musl/-/rollup-linux-x64-musl-4.70.2.tgz",
						"integrity": "sha512-rollupmusl=="
					}
				}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		srv.Start()
		defer srv.Close()

		client := registry.NewClient(srv.URL, t.TempDir())
		ctx := context.Background()

		// Unscoped version manifest.
		esbuild, err := client.FetchVersionMeta(ctx, "esbuild", "0.28.2")
		if err != nil {
			t.Fatalf("FetchVersionMeta(esbuild@0.28.2) failed: %v", err)
		}
		if esbuild.Name != "esbuild" || esbuild.Version != "0.28.2" {
			t.Errorf("got name/version %q/%q, want esbuild/0.28.2", esbuild.Name, esbuild.Version)
		}
		if !reflect.DeepEqual(esbuild.Dependencies, map[string]string{"helper": "^1.0.0"}) {
			t.Errorf("esbuild.Dependencies = %#v", esbuild.Dependencies)
		}
		wantOpt := map[string]string{"@esbuild/linux-x64": "0.28.2", "@esbuild/darwin-arm64": "0.28.2"}
		if !reflect.DeepEqual(esbuild.OptionalDependencies, wantOpt) {
			t.Errorf("esbuild.OptionalDependencies = %#v, want %#v", esbuild.OptionalDependencies, wantOpt)
		}
		if !reflect.DeepEqual(esbuild.OS, []string{"linux", "darwin", "win32"}) {
			t.Errorf("esbuild.OS = %#v", esbuild.OS)
		}
		if !reflect.DeepEqual(esbuild.CPU, []string{"x64", "arm64"}) {
			t.Errorf("esbuild.CPU = %#v", esbuild.CPU)
		}
		if !reflect.DeepEqual(esbuild.Bin, map[string]string{"esbuild": "bin/esbuild"}) {
			t.Errorf("esbuild.Bin = %#v", esbuild.Bin)
		}
		if esbuild.Dist.Tarball != "https://registry.npmjs.org/esbuild/-/esbuild-0.28.2.tgz" || esbuild.Dist.Integrity != "sha512-esbuild==" {
			t.Errorf("esbuild.Dist = %+v", esbuild.Dist)
		}

		// Scoped version manifest with libc.
		rollup, err := client.FetchVersionMeta(ctx, "@rollup/rollup-linux-x64-musl", "4.70.2")
		if err != nil {
			t.Fatalf("FetchVersionMeta(@rollup/rollup-linux-x64-musl@4.70.2) failed: %v", err)
		}
		if rollup.Name != "@rollup/rollup-linux-x64-musl" || rollup.Version != "4.70.2" {
			t.Errorf("got name/version %q/%q", rollup.Name, rollup.Version)
		}
		if !reflect.DeepEqual(rollup.OS, []string{"linux"}) {
			t.Errorf("rollup.OS = %#v, want [linux]", rollup.OS)
		}
		if !reflect.DeepEqual(rollup.CPU, []string{"x64"}) {
			t.Errorf("rollup.CPU = %#v, want [x64]", rollup.CPU)
		}
		if !reflect.DeepEqual(rollup.Libc, []string{"musl"}) {
			t.Errorf("rollup.Libc = %#v, want [musl]", rollup.Libc)
		}
		if rollup.OptionalDependencies != nil {
			t.Errorf("rollup.OptionalDependencies = %#v, want nil", rollup.OptionalDependencies)
		}
		if !reflect.DeepEqual(rollup.Bin, map[string]string{"rollup-linux-x64-musl": "./rollup.node"}) {
			t.Errorf("rollup.Bin = %#v", rollup.Bin)
		}
		if rollup.Dist.Integrity != "sha512-rollupmusl==" {
			t.Errorf("rollup.Dist = %+v", rollup.Dist)
		}

		mu.Lock()
		defer mu.Unlock()
		wantPaths := []string{"/esbuild/0.28.2", "/@rollup%2frollup-linux-x64-musl/4.70.2"}
		if !reflect.DeepEqual(seenPaths, wantPaths) {
			t.Errorf("seenPaths = %#v, want %#v", seenPaths, wantPaths)
		}
		if !reflect.DeepEqual(seenURIs, wantPaths) {
			t.Errorf("seenURIs = %#v, want %#v", seenURIs, wantPaths)
		}
		wantAccepts := []string{registry.AbbreviatedAcceptHeader, registry.AbbreviatedAcceptHeader}
		if !reflect.DeepEqual(seenAccepts, wantAccepts) {
			t.Errorf("seenAccepts = %#v, want %#v", seenAccepts, wantAccepts)
		}
	})

	t.Run("fallback name and version when omitted in version manifest", func(t *testing.T) {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"bin": "./cli.js",
				"os": "linux",
				"dist": {"tarball": "https://example.invalid/tool-1.2.3.tgz"}
			}`))
		}))
		srv.Start()
		defer srv.Close()

		client := registry.NewClient(srv.URL, t.TempDir())
		vm, err := client.FetchVersionMeta(context.Background(), "@scope/my-tool", "1.2.3")
		if err != nil {
			t.Fatalf("FetchVersionMeta failed: %v", err)
		}
		if vm.Name != "@scope/my-tool" {
			t.Errorf("vm.Name = %q, want %q", vm.Name, "@scope/my-tool")
		}
		if vm.Version != "1.2.3" {
			t.Errorf("vm.Version = %q, want %q", vm.Version, "1.2.3")
		}
		if !reflect.DeepEqual(vm.Bin, map[string]string{"my-tool": "./cli.js"}) {
			t.Errorf("vm.Bin = %#v, want map[my-tool:./cli.js]", vm.Bin)
		}
	})

	t.Run("immutable cache hit makes zero HTTP requests", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"name": "@rollup/rollup-linux-x64-musl",
				"version": "4.70.2",
				"os": ["linux"],
				"cpu": ["x64"],
				"libc": ["musl"],
				"dist": {"tarball": "https://example.invalid/rollup.tgz", "integrity": "sha512-cached=="}
			}`))
		}))
		srv.Start()
		defer srv.Close()

		cacheDir := t.TempDir()
		client := registry.NewClient(srv.URL, cacheDir)
		ctx := context.Background()

		// 1st call populates immutable cache.
		vm1, err := client.FetchVersionMeta(ctx, "@rollup/rollup-linux-x64-musl", "4.70.2")
		if err != nil {
			t.Fatalf("1st FetchVersionMeta failed: %v", err)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("HTTP calls after 1st fetch = %d, want 1", got)
		}

		// Verify expected immutable cache path: <CacheDir>/versions/<encoded>@<ver>.json.
		encoded := config.EncodePackageName("@rollup/rollup-linux-x64-musl")
		cachePath := filepath.Join(cacheDir, "versions", encoded+"@4.70.2.json")
		if _, err := os.Stat(cachePath); err != nil {
			t.Fatalf("expected version cache file at %s: %v", cachePath, err)
		}

		// 2nd call hits cache directly with 0 HTTP requests.
		vm2, err := client.FetchVersionMeta(ctx, "@rollup/rollup-linux-x64-musl", "4.70.2")
		if err != nil {
			t.Fatalf("2nd FetchVersionMeta failed: %v", err)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("HTTP calls after 2nd fetch = %d, want 1 (cache hit must make 0 HTTP requests)", got)
		}
		if !reflect.DeepEqual(vm2, vm1) {
			t.Errorf("cached vm2 = %+v, want %+v", vm2, vm1)
		}

		// 3rd call succeeds even after server shuts down.
		srv.Close()
		vm3, err := client.FetchVersionMeta(ctx, "@rollup/rollup-linux-x64-musl", "4.70.2")
		if err != nil {
			t.Fatalf("3rd FetchVersionMeta after server close failed: %v", err)
		}
		if !reflect.DeepEqual(vm3, vm1) {
			t.Errorf("offline cached vm3 = %+v, want %+v", vm3, vm1)
		}
	})

	t.Run("corrupt cache file automatically recovered by refetching", func(t *testing.T) {
		corruptCases := []struct {
			name    string
			content string
		}{
			{name: "truncated JSON", content: `{"name": "esbuild", "version":`},
			{name: "JSON array instead of object", content: `["not","an","object"]`},
			{name: "empty file", content: ``},
		}

		for _, tc := range corruptCases {
			t.Run(tc.name, func(t *testing.T) {
				var calls atomic.Int32
				srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{
						"name": "@esbuild/linux-x64",
						"version": "0.28.2",
						"os": ["linux"],
						"cpu": ["x64"],
						"dist": {"tarball": "https://example.invalid/esbuild-linux-x64.tgz", "integrity": "sha512-recovered=="}
					}`))
				}))
				srv.Start()
				defer srv.Close()

				cacheDir := t.TempDir()
				encoded := config.EncodePackageName("@esbuild/linux-x64")
				cachePath := filepath.Join(cacheDir, "versions", encoded+"@0.28.2.json")
				if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
					t.Fatalf("MkdirAll: %v", err)
				}
				if err := os.WriteFile(cachePath, []byte(tc.content), 0o644); err != nil {
					t.Fatalf("WriteFile corrupt cache: %v", err)
				}

				client := registry.NewClient(srv.URL, cacheDir)
				ctx := context.Background()

				// 1st call detects corrupt cache, removes it, refetches from server, and rewrites cache.
				vm, err := client.FetchVersionMeta(ctx, "@esbuild/linux-x64", "0.28.2")
				if err != nil {
					t.Fatalf("FetchVersionMeta failed to recover from corrupt cache: %v", err)
				}
				if got := calls.Load(); got != 1 {
					t.Fatalf("HTTP calls = %d, want 1", got)
				}
				if vm.Dist.Integrity != "sha512-recovered==" || !reflect.DeepEqual(vm.OS, []string{"linux"}) {
					t.Errorf("unexpected recovered vm: %+v", vm)
				}

				// 2nd call should now hit the repaired cache with 0 additional HTTP requests.
				vm2, err := client.FetchVersionMeta(ctx, "@esbuild/linux-x64", "0.28.2")
				if err != nil {
					t.Fatalf("2nd FetchVersionMeta after recovery failed: %v", err)
				}
				if got := calls.Load(); got != 1 {
					t.Fatalf("HTTP calls after recovery = %d, want 1", got)
				}
				if !reflect.DeepEqual(vm2, vm) {
					t.Errorf("vm2 = %+v, want %+v", vm2, vm)
				}
			})
		}
	})

	t.Run("HTTP 404 500 and malformed JSON responses", func(t *testing.T) {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.EscapedPath() {
			case "/missing-pkg/1.0.0", "/@scope%2fmissing/9.9.9":
				w.WriteHeader(http.StatusNotFound)
			case "/server-error/1.0.0":
				w.WriteHeader(http.StatusInternalServerError)
			case "/bad-json/1.0.0":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{not valid json`))
			case "/array-json/1.0.0":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`[]`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		srv.Start()
		defer srv.Close()

		cacheDir := t.TempDir()
		client := registry.NewClient(srv.URL, cacheDir)
		ctx := context.Background()

		if _, err := client.FetchVersionMeta(ctx, "missing-pkg", "1.0.0"); !errors.Is(err, registry.ErrPackageNotFound) {
			t.Errorf("404 unscoped err = %v, want wrapped ErrPackageNotFound", err)
		}
		if _, err := client.FetchVersionMeta(ctx, "@scope/missing", "9.9.9"); !errors.Is(err, registry.ErrPackageNotFound) {
			t.Errorf("404 scoped err = %v, want wrapped ErrPackageNotFound", err)
		}

		_, err500 := client.FetchVersionMeta(ctx, "server-error", "1.0.0")
		if err500 == nil {
			t.Fatalf("expected error for HTTP 500, got nil")
		}
		if errors.Is(err500, registry.ErrPackageNotFound) {
			t.Errorf("HTTP 500 should not wrap ErrPackageNotFound: %v", err500)
		}

		if _, err := client.FetchVersionMeta(ctx, "bad-json", "1.0.0"); err == nil {
			t.Errorf("expected error for malformed JSON, got nil")
		}
		if _, err := client.FetchVersionMeta(ctx, "array-json", "1.0.0"); err == nil {
			t.Errorf("expected error for array JSON, got nil")
		}

		// None of the failed fetches should leave files in cache.
		if _, err := os.Stat(filepath.Join(cacheDir, "versions")); !errors.Is(err, os.ErrNotExist) {
			entries, readErr := os.ReadDir(filepath.Join(cacheDir, "versions"))
			if readErr == nil && len(entries) > 0 {
				t.Errorf("expected no cached files after errors, found %d", len(entries))
			}
		}
	})

	t.Run("path traversal and invalid arguments rejected without network calls", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"name":"ok","version":"1.0.0"}`))
		}))
		srv.Start()
		defer srv.Close()

		client := registry.NewClient(srv.URL, t.TempDir())
		ctx := context.Background()

		var nilClient *registry.Client
		if _, err := nilClient.FetchVersionMeta(ctx, "esbuild", "0.28.2"); err == nil {
			t.Errorf("nil client expected error, got nil")
		}

		invalidCases := []struct {
			label   string
			pkgName string
			version string
		}{
			{label: "empty version", pkgName: "esbuild", version: ""},
			{label: "whitespace version", pkgName: "esbuild", version: "   "},
			{label: "parent traversal version", pkgName: "esbuild", version: "../evil"},
			{label: "nested traversal version", pkgName: "esbuild", version: "1.0.0/../../evil"},
			{label: "dotdot version", pkgName: "esbuild", version: ".."},
			{label: "dot version", pkgName: "esbuild", version: "."},
			{label: "slash in version", pkgName: "esbuild", version: "1.0.0/foo"},
			{label: "backslash in version", pkgName: "esbuild", version: `1.0.0\foo`},
			{label: "newline in version", pkgName: "esbuild", version: "1.0.0\n"},
			{label: "null byte in version", pkgName: "esbuild", version: "1.0.0\x00"},
			{label: "empty package name", pkgName: "", version: "1.0.0"},
			{label: "whitespace package name", pkgName: "   ", version: "1.0.0"},
			{label: "dotdot package name", pkgName: "..", version: "1.0.0"},
			{label: "dot package name", pkgName: ".", version: "1.0.0"},
			{label: "backslash in package name", pkgName: `..\evil`, version: "1.0.0"},
			{label: "newline in package name", pkgName: "pkg\nname", version: "1.0.0"},
			{label: "null byte in package name", pkgName: "pkg\x00name", version: "1.0.0"},
		}

		for _, tc := range invalidCases {
			t.Run(tc.label, func(t *testing.T) {
				if _, err := client.FetchVersionMeta(ctx, tc.pkgName, tc.version); err == nil {
					t.Errorf("FetchVersionMeta(%q, %q) expected error, got nil", tc.pkgName, tc.version)
				}
			})
		}

		if got := calls.Load(); got != 0 {
			t.Errorf("HTTP calls for invalid arguments = %d, want 0", got)
		}
	})

	t.Run("concurrent calls are race-safe and populate cache cleanly", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"name": "@rollup/rollup-linux-x64-musl",
				"version": "4.70.2",
				"os": ["linux"],
				"cpu": ["x64"],
				"libc": ["musl"],
				"dist": {"tarball": "https://example.invalid/rollup.tgz", "integrity": "sha512-conc=="}
			}`))
		}))
		srv.Start()
		defer srv.Close()

		cacheDir := t.TempDir()
		client := registry.NewClient(srv.URL, cacheDir)

		const workers = 16
		var wg sync.WaitGroup
		errs := make(chan error, workers)

		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				vm, err := client.FetchVersionMeta(context.Background(), "@rollup/rollup-linux-x64-musl", "4.70.2")
				if err != nil {
					errs <- err
					return
				}
				if vm.Version != "4.70.2" || !reflect.DeepEqual(vm.Libc, []string{"musl"}) {
					errs <- fmt.Errorf("unexpected vm: %+v", vm)
				}
			}()
		}

		wg.Wait()
		close(errs)
		for err := range errs {
			t.Errorf("concurrent FetchVersionMeta error: %v", err)
		}

		if got := calls.Load(); got != 1 {
			t.Errorf("HTTP calls across %d concurrent identical fetches = %d, want 1", workers, got)
		}

		entries, err := os.ReadDir(filepath.Join(cacheDir, "versions"))
		if err != nil {
			t.Fatalf("ReadDir(versions): %v", err)
		}
		for _, e := range entries {
			if strings.Contains(e.Name(), ".tmp-") {
				t.Errorf("leftover temp file in versions cache dir: %s", e.Name())
			}
		}
	})
}

func TestVersionMetaPeerDependenciesAndMeta(t *testing.T) {
	tests := []struct {
		name         string
		rawJSON      string
		wantPeerDeps map[string]string
		wantPeerMeta map[string]registry.PeerDepMeta
		wantErr      bool
	}{
		{
			name: "normal peerDependencies and peerDependenciesMeta with optional true and false",
			rawJSON: `{
				"name": "eslint-plugin-react",
				"version": "7.37.0",
				"peerDependencies": {
					"eslint": "^3 || ^4 || ^5 || ^6 || ^7 || ^8 || ^9.7",
					"@types/react": ">=18.0.0",
					"typescript": ">=5.0.0"
				},
				"peerDependenciesMeta": {
					"@types/react": {"optional": true},
					"eslint": {"optional": false},
					"typescript": {}
				}
			}`,
			wantPeerDeps: map[string]string{
				"eslint":       "^3 || ^4 || ^5 || ^6 || ^7 || ^8 || ^9.7",
				"@types/react": ">=18.0.0",
				"typescript":   ">=5.0.0",
			},
			wantPeerMeta: map[string]registry.PeerDepMeta{
				"@types/react": {Optional: true},
			},
		},
		{
			name:         "omitted peerDependencies and peerDependenciesMeta",
			rawJSON:      `{"name":"plain","version":"1.0.0"}`,
			wantPeerDeps: nil,
			wantPeerMeta: nil,
		},
		{
			name:         "null peerDependencies and peerDependenciesMeta",
			rawJSON:      `{"name":"null-peers","version":"1.0.0","peerDependencies":null,"peerDependenciesMeta":null}`,
			wantPeerDeps: nil,
			wantPeerMeta: nil,
		},
		{
			name:         "empty objects for peerDependencies and peerDependenciesMeta",
			rawJSON:      `{"name":"empty-peers","version":"1.0.0","peerDependencies":{},"peerDependenciesMeta":{}}`,
			wantPeerDeps: map[string]string{},
			wantPeerMeta: nil,
		},
		{
			name:         "empty array for peerDependencies is tolerated as nil",
			rawJSON:      `{"name":"arr-peers","version":"1.0.0","peerDependencies":[]}`,
			wantPeerDeps: nil,
			wantPeerMeta: nil,
		},
		{
			name:    "non-empty array for peerDependencies errors",
			rawJSON: `{"name":"bad-peers","version":"1.0.0","peerDependencies":["react"]}`,
			wantErr: true,
		},
		{
			name:    "non-string value in peerDependencies errors",
			rawJSON: `{"name":"bad-peer-val","version":"1.0.0","peerDependencies":{"react":18}}`,
			wantErr: true,
		},
		{
			name:    "string value for peerDependencies errors",
			rawJSON: `{"name":"bad-peer-str","version":"1.0.0","peerDependencies":"react@^18"}`,
			wantErr: true,
		},
		{
			name: "peerDependenciesMeta with all optional false normalizes to nil",
			rawJSON: `{
				"name": "all-required",
				"version": "1.0.0",
				"peerDependencies": {"react": "^18.0.0"},
				"peerDependenciesMeta": {
					"react": {"optional": false},
					"react-dom": {}
				}
			}`,
			wantPeerDeps: map[string]string{"react": "^18.0.0"},
			wantPeerMeta: nil,
		},
		{
			name: "peerDependenciesMeta non-object top-level values safely ignored",
			rawJSON: `{
				"name": "meta-array",
				"version": "1.0.0",
				"peerDependencies": {"react": "^18.0.0"},
				"peerDependenciesMeta": ["react"]
			}`,
			wantPeerDeps: map[string]string{"react": "^18.0.0"},
			wantPeerMeta: nil,
		},
		{
			name: "peerDependenciesMeta primitive top-level value safely ignored",
			rawJSON: `{
				"name": "meta-prim",
				"version": "1.0.0",
				"peerDependenciesMeta": true
			}`,
			wantPeerDeps: nil,
			wantPeerMeta: nil,
		},
		{
			name: "peerDependenciesMeta malformed entries skipped while valid entries preserved",
			rawJSON: `{
				"name": "mixed-meta",
				"version": "1.0.0",
				"peerDependencies": {
					"react": "^18.0.0",
					"react-dom": "^18.0.0",
					"vue": "^3.0.0"
				},
				"peerDependenciesMeta": {
					"": {"optional": true},
					"   ": {"optional": true},
					"null-entry": null,
					"bool-entry": true,
					"num-entry": 42,
					"str-entry": "optional",
					"arr-entry": [],
					"wrong-field-type": {"optional": "yes"},
					" react ": {"optional": true, "extraField": "ignored"},
					"react-dom": {"optional": false},
					"vue": {"optional": true}
				}
			}`,
			wantPeerDeps: map[string]string{
				"react":     "^18.0.0",
				"react-dom": "^18.0.0",
				"vue":       "^3.0.0",
			},
			wantPeerMeta: map[string]registry.PeerDepMeta{
				"react": {Optional: true},
				"vue":   {Optional: true},
			},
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
			if !reflect.DeepEqual(vm.PeerDependencies, tc.wantPeerDeps) {
				t.Errorf("vm.PeerDependencies = %#v, want %#v", vm.PeerDependencies, tc.wantPeerDeps)
			}
			if !reflect.DeepEqual(vm.PeerDependenciesMeta, tc.wantPeerMeta) {
				t.Errorf("vm.PeerDependenciesMeta = %#v, want %#v", vm.PeerDependenciesMeta, tc.wantPeerMeta)
			}
		})
	}
}

func TestAbbreviatedMetadataPeerDependenciesEndToEnd(t *testing.T) {
	abbreviatedPayload := `{
		"name": "@testing-library/react",
		"dist-tags": {"latest": "16.0.1"},
		"versions": {
			"16.0.0": {
				"name": "@testing-library/react",
				"version": "16.0.0",
				"dependencies": {"@babel/runtime": "^7.12.5"},
				"peerDependencies": {
					"react": "^18.0.0",
					"react-dom": "^18.0.0"
				},
				"peerDependenciesMeta": {
					"react": {"optional": false},
					"@types/react-dom": {"optional": true}
				},
				"dist": {
					"tarball": "https://example.invalid/rtl-16.0.0.tgz",
					"integrity": "sha512-rtl1600=="
				}
			},
			"16.0.1": {
				"name": "@testing-library/react",
				"version": "16.0.1",
				"dependencies": {"@babel/runtime": "^7.12.5"},
				"peerDependencies": {
					"@types/react": "^18.0.0",
					"react": "^18.0.0",
					"react-dom": "^18.0.0"
				},
				"peerDependenciesMeta": {
					"@types/react": {"optional": true},
					"broken": "not-an-object"
				},
				"dist": {
					"tarball": "https://example.invalid/rtl-16.0.1.tgz",
					"integrity": "sha512-rtl1601=="
				}
			}
		}
	}`

	versionPayload := `{
		"name": "@testing-library/react",
		"version": "16.0.1",
		"peerDependencies": {
			"@types/react": "^18.0.0",
			"react": "^18.0.0",
			"react-dom": "^18.0.0"
		},
		"peerDependenciesMeta": {
			"@types/react": {"optional": true},
			"react": {"optional": false}
		},
		"dist": {
			"tarball": "https://example.invalid/rtl-16.0.1.tgz",
			"integrity": "sha512-rtl1601=="
		}
	}`

	var gotAccept []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAccept = append(gotAccept, r.Header.Get("Accept"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.EscapedPath() {
		case "/@testing-library%2freact":
			w.Header().Set("ETag", `"rtl-etag"`)
			_, _ = w.Write([]byte(abbreviatedPayload))
		case "/@testing-library%2freact/16.0.1":
			_, _ = w.Write([]byte(versionPayload))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	client := registry.NewClient(srv.URL, cacheDir)
	ctx := context.Background()

	meta, err := client.FetchPackageMeta(ctx, "@testing-library/react")
	if err != nil {
		t.Fatalf("FetchPackageMeta failed: %v", err)
	}

	v1600, ok := meta.Versions["16.0.0"]
	if !ok {
		t.Fatalf("missing version 16.0.0")
	}
	wantPeers1600 := map[string]string{"react": "^18.0.0", "react-dom": "^18.0.0"}
	if !reflect.DeepEqual(v1600.PeerDependencies, wantPeers1600) {
		t.Errorf("16.0.0 PeerDependencies = %#v, want %#v", v1600.PeerDependencies, wantPeers1600)
	}
	wantMeta1600 := map[string]registry.PeerDepMeta{"@types/react-dom": {Optional: true}}
	if !reflect.DeepEqual(v1600.PeerDependenciesMeta, wantMeta1600) {
		t.Errorf("16.0.0 PeerDependenciesMeta = %#v, want %#v", v1600.PeerDependenciesMeta, wantMeta1600)
	}

	v1601, ok := meta.Versions["16.0.1"]
	if !ok {
		t.Fatalf("missing version 16.0.1")
	}
	wantPeers1601 := map[string]string{
		"@types/react": "^18.0.0",
		"react":        "^18.0.0",
		"react-dom":    "^18.0.0",
	}
	if !reflect.DeepEqual(v1601.PeerDependencies, wantPeers1601) {
		t.Errorf("16.0.1 PeerDependencies = %#v, want %#v", v1601.PeerDependencies, wantPeers1601)
	}
	wantMeta1601 := map[string]registry.PeerDepMeta{"@types/react": {Optional: true}}
	if !reflect.DeepEqual(v1601.PeerDependenciesMeta, wantMeta1601) {
		t.Errorf("16.0.1 PeerDependenciesMeta = %#v, want %#v", v1601.PeerDependenciesMeta, wantMeta1601)
	}

	// Verify FetchVersionMeta also parses and caches PeerDependencies & PeerDependenciesMeta.
	vm1, err := client.FetchVersionMeta(ctx, "@testing-library/react", "16.0.1")
	if err != nil {
		t.Fatalf("FetchVersionMeta (network) failed: %v", err)
	}
	if !reflect.DeepEqual(vm1.PeerDependencies, wantPeers1601) {
		t.Errorf("FetchVersionMeta PeerDependencies = %#v, want %#v", vm1.PeerDependencies, wantPeers1601)
	}
	if !reflect.DeepEqual(vm1.PeerDependenciesMeta, wantMeta1601) {
		t.Errorf("FetchVersionMeta PeerDependenciesMeta = %#v, want %#v", vm1.PeerDependenciesMeta, wantMeta1601)
	}

	// Second call hits cache and must preserve PeerDependencies & normalized PeerDependenciesMeta.
	vm2, err := client.FetchVersionMeta(ctx, "@testing-library/react", "16.0.1")
	if err != nil {
		t.Fatalf("FetchVersionMeta (cached) failed: %v", err)
	}
	if !reflect.DeepEqual(vm2.PeerDependencies, wantPeers1601) || !reflect.DeepEqual(vm2.PeerDependenciesMeta, wantMeta1601) {
		t.Errorf("cached FetchVersionMeta mismatch: peers=%#v meta=%#v", vm2.PeerDependencies, vm2.PeerDependenciesMeta)
	}

	for i, acc := range gotAccept {
		if acc != registry.AbbreviatedAcceptHeader {
			t.Errorf("request %d Accept = %q, want %q", i+1, acc, registry.AbbreviatedAcceptHeader)
		}
	}
}
