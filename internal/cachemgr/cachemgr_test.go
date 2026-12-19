package cachemgr_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tako-dayo8/n1/internal/cachemgr"
	"github.com/tako-dayo8/n1/internal/config"
)

func newTestConfig(t *testing.T) *config.Config {
	t.Helper()
	return &config.Config{
		Home: filepath.Join(t.TempDir(), "n1-home"),
	}
}

func writeTestFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir parent for %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func createSymlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir parent for symlink %s: %v", link, err)
	}
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("skipping symlink test on Windows: %v", err)
		}
		t.Fatalf("create symlink %s -> %s: %v", link, target, err)
	}
}

func assertFileContent(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("content mismatch for %s: got %q, want %q", path, got, want)
	}
}

func assertNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s not to exist, got err=%v", path, err)
	}
}

func TestDir(t *testing.T) {
	t.Run("cleaned absolute cache dir", func(t *testing.T) {
		base := t.TempDir()
		uncleanHome := filepath.Join(base, "sub", "..", "n1-home", ".")
		m := cachemgr.NewManager(&config.Config{Home: uncleanHome})

		got, err := m.Dir()
		if err != nil {
			t.Fatalf("Dir() returned unexpected error: %v", err)
		}
		want := filepath.Clean(filepath.Join(base, "n1-home", "cache"))
		if !filepath.IsAbs(got) {
			t.Fatalf("Dir() = %q is not absolute", got)
		}
		if got != want {
			t.Fatalf("Dir() = %q, want %q", got, want)
		}
	})

	t.Run("relative home resolves to cleaned absolute path", func(t *testing.T) {
		relHome := filepath.Join("relative-n1-home", "nested", "..")
		m := cachemgr.NewManager(&config.Config{Home: relHome})

		got, err := m.Dir()
		if err != nil {
			t.Fatalf("Dir() returned unexpected error: %v", err)
		}
		want, err := filepath.Abs(filepath.Join("relative-n1-home", "cache"))
		if err != nil {
			t.Fatalf("filepath.Abs failed: %v", err)
		}
		want = filepath.Clean(want)
		if !filepath.IsAbs(got) || got != want {
			t.Fatalf("Dir() = %q, want %q", got, want)
		}
	})

	t.Run("invalid manager and config errors", func(t *testing.T) {
		cases := []struct {
			name string
			mgr  *cachemgr.Manager
		}{
			{name: "nil manager", mgr: nil},
			{name: "nil config", mgr: cachemgr.NewManager(nil)},
			{name: "empty home", mgr: cachemgr.NewManager(&config.Config{Home: ""})},
			{name: "whitespace home", mgr: cachemgr.NewManager(&config.Config{Home: "   \t\n "})},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got, err := tc.mgr.Dir(); err == nil {
					t.Fatalf("expected error for %s, got %q", tc.name, got)
				}
			})
		}
	})
}

func TestParseTargets(t *testing.T) {
	wantAll := []cachemgr.Target{
		cachemgr.TargetMetadata,
		cachemgr.TargetStore,
		cachemgr.TargetX,
		cachemgr.TargetNodeIndex,
		cachemgr.TargetTmp,
	}

	t.Run("empty returns all 5 in canonical order", func(t *testing.T) {
		for _, input := range [][]string{nil, {}} {
			got, err := cachemgr.ParseTargets(input)
			if err != nil {
				t.Fatalf("ParseTargets(%v) unexpected error: %v", input, err)
			}
			if len(got) != len(wantAll) {
				t.Fatalf("ParseTargets(%v) len = %d, want %d", input, len(got), len(wantAll))
			}
			for i := range wantAll {
				if got[i] != wantAll[i] {
					t.Fatalf("ParseTargets(%v)[%d] = %q, want %q", input, i, got[i], wantAll[i])
				}
			}
			// Mutate returned slice and ensure canonical list is unaffected.
			got[0] = "mutated"
		}
		again, err := cachemgr.ParseTargets(nil)
		if err != nil {
			t.Fatalf("second ParseTargets(nil) unexpected error: %v", err)
		}
		if again[0] != cachemgr.TargetMetadata {
			t.Fatalf("canonical targets mutated: got %q, want %q", again[0], cachemgr.TargetMetadata)
		}
	})

	t.Run("case and whitespace normalization", func(t *testing.T) {
		got, err := cachemgr.ParseTargets([]string{
			"  METADATA ",
			"\tStore\n",
			" X ",
			"Node-Index",
			"TMP",
		})
		if err != nil {
			t.Fatalf("ParseTargets unexpected error: %v", err)
		}
		if len(got) != len(wantAll) {
			t.Fatalf("len = %d, want %d", len(got), len(wantAll))
		}
		for i := range wantAll {
			if got[i] != wantAll[i] {
				t.Fatalf("got[%d] = %q, want %q", i, got[i], wantAll[i])
			}
		}
	})

	t.Run("deduplication preserves first-seen order", func(t *testing.T) {
		got, err := cachemgr.ParseTargets([]string{
			"tmp",
			"store",
			"TMP",
			"  metadata  ",
			"Store",
			"node-index",
			"metadata",
		})
		if err != nil {
			t.Fatalf("ParseTargets unexpected error: %v", err)
		}
		want := []cachemgr.Target{
			cachemgr.TargetTmp,
			cachemgr.TargetStore,
			cachemgr.TargetMetadata,
			cachemgr.TargetNodeIndex,
		}
		if len(got) != len(want) {
			t.Fatalf("got %v (len %d), want %v (len %d)", got, len(got), want, len(want))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("got[%d] = %q, want %q (full=%v)", i, got[i], want[i], got)
			}
		}
	})

	t.Run("unknown target returns error listing valid names", func(t *testing.T) {
		badInputs := [][]string{
			{"toolchains"},
			{"global"},
			{"store", "unknown-area"},
			{""},
			{"   "},
		}
		for _, args := range badInputs {
			got, err := cachemgr.ParseTargets(args)
			if err == nil {
				t.Fatalf("ParseTargets(%v) expected error, got %v", args, got)
			}
			msg := err.Error()
			for _, valid := range cachemgr.AllTargets {
				if !strings.Contains(msg, string(valid)) {
					t.Errorf("error %q for %v missing valid target %q", msg, args, valid)
				}
			}
		}
	})
}

func TestStatusNonExistentAreas(t *testing.T) {
	cfg := newTestConfig(t)
	m := cachemgr.NewManager(cfg)

	report, err := m.Status()
	if err != nil {
		t.Fatalf("Status() on non-existent dirs returned error: %v", err)
	}

	wantCacheDir, err := m.Dir()
	if err != nil {
		t.Fatalf("Dir() failed: %v", err)
	}
	if report.CacheDir != wantCacheDir {
		t.Fatalf("CacheDir = %q, want %q", report.CacheDir, wantCacheDir)
	}
	if report.TotalBytes != 0 {
		t.Fatalf("TotalBytes = %d, want 0", report.TotalBytes)
	}
	if len(report.Areas) != 5 {
		t.Fatalf("len(Areas) = %d, want 5", len(report.Areas))
	}

	wantPaths := map[cachemgr.Target]string{
		cachemgr.TargetMetadata:  filepath.Clean(cfg.MetadataCacheDir()),
		cachemgr.TargetStore:     filepath.Clean(cfg.StoreDir()),
		cachemgr.TargetX:         filepath.Clean(cfg.XCacheDir()),
		cachemgr.TargetNodeIndex: filepath.Clean(cfg.NodeIndexCacheFile()),
		cachemgr.TargetTmp:       filepath.Clean(cfg.TmpDir()),
	}

	for i, wantTarget := range cachemgr.AllTargets {
		area := report.Areas[i]
		if area.Target != wantTarget {
			t.Errorf("Areas[%d].Target = %q, want %q", i, area.Target, wantTarget)
		}
		if area.Path != wantPaths[wantTarget] {
			t.Errorf("Areas[%d].Path = %q, want %q", i, area.Path, wantPaths[wantTarget])
		}
		if area.Entries != 0 || area.Bytes != 0 {
			t.Errorf("Areas[%d] (%s) = {Entries:%d Bytes:%d}, want {0, 0}", i, area.Target, area.Entries, area.Bytes)
		}
	}

	// Status must not create directories on disk.
	assertNotExist(t, cfg.CacheDir())
	assertNotExist(t, cfg.TmpDir())
}

func TestStatusConfigValidationErrors(t *testing.T) {
	cases := []*cachemgr.Manager{
		nil,
		cachemgr.NewManager(nil),
		cachemgr.NewManager(&config.Config{Home: ""}),
		cachemgr.NewManager(&config.Config{Home: "   "}),
	}
	for i, m := range cases {
		if _, err := m.Status(); err == nil {
			t.Fatalf("case %d: expected error from Status()", i)
		}
	}
}

func TestStatusPopulatedFiveAreas(t *testing.T) {
	cfg := newTestConfig(t)
	m := cachemgr.NewManager(cfg)

	// metadata: 2 direct files + 1 direct subdir (containing 2 files) -> 3 entries
	writeTestFile(t, filepath.Join(cfg.MetadataCacheDir(), "lodash.json"), bytes.Repeat([]byte("a"), 120))
	writeTestFile(t, filepath.Join(cfg.MetadataCacheDir(), "lodash.etag"), bytes.Repeat([]byte("b"), 30))
	writeTestFile(t, filepath.Join(cfg.MetadataCacheDir(), "@types+node", "meta.json"), bytes.Repeat([]byte("c"), 200))
	writeTestFile(t, filepath.Join(cfg.MetadataCacheDir(), "@types+node", "meta.etag"), bytes.Repeat([]byte("d"), 50))
	const wantMetadataEntries = 3
	const wantMetadataBytes int64 = 120 + 30 + 200 + 50

	// store: 2 direct package dirs with nested files -> 2 entries
	writeTestFile(t, filepath.Join(cfg.StoreDir(), "lodash@4.17.21", "package.json"), bytes.Repeat([]byte("e"), 512))
	writeTestFile(t, filepath.Join(cfg.StoreDir(), "lodash@4.17.21", "lib", "index.js"), bytes.Repeat([]byte("f"), 1024))
	writeTestFile(t, filepath.Join(cfg.StoreDir(), "ms@2.1.3", "index.js"), bytes.Repeat([]byte("g"), 256))
	const wantStoreEntries = 2
	const wantStoreBytes int64 = 512 + 1024 + 256

	// x: 1 isolated env dir -> 1 entry
	writeTestFile(t, filepath.Join(cfg.XCacheDir(), "tsx-4.20.0", "n1.lock"), bytes.Repeat([]byte("h"), 300))
	writeTestFile(t, filepath.Join(cfg.XCacheDir(), "tsx-4.20.0", "node_modules", "tsx", "cli.js"), bytes.Repeat([]byte("i"), 700))
	const wantXEntries = 1
	const wantXBytes int64 = 300 + 700

	// node-index: primary + .meta + .etag -> 1 entry, combined bytes
	writeTestFile(t, cfg.NodeIndexCacheFile(), bytes.Repeat([]byte("j"), 2048))
	writeTestFile(t, cfg.NodeIndexCacheFile()+".meta", bytes.Repeat([]byte("k"), 64))
	writeTestFile(t, cfg.NodeIndexCacheFile()+".etag", bytes.Repeat([]byte("l"), 32))
	// Unrelated sibling in cache/ must NOT be counted in node-index.
	writeTestFile(t, filepath.Join(cfg.CacheDir(), "unrelated.json"), bytes.Repeat([]byte("z"), 9999))
	const wantNodeIndexEntries = 1
	const wantNodeIndexBytes int64 = 2048 + 64 + 32

	// tmp: 2 direct entries (1 file, 1 staging dir) -> 2 entries
	writeTestFile(t, filepath.Join(cfg.TmpDir(), "download.tgz"), bytes.Repeat([]byte("m"), 400))
	writeTestFile(t, filepath.Join(cfg.TmpDir(), "stage-123", "file.txt"), bytes.Repeat([]byte("n"), 100))
	const wantTmpEntries = 2
	const wantTmpBytes int64 = 400 + 100

	report, err := m.Status()
	if err != nil {
		t.Fatalf("Status() error: %v", err)
	}

	want := []struct {
		target  cachemgr.Target
		entries int
		bytes   int64
	}{
		{cachemgr.TargetMetadata, wantMetadataEntries, wantMetadataBytes},
		{cachemgr.TargetStore, wantStoreEntries, wantStoreBytes},
		{cachemgr.TargetX, wantXEntries, wantXBytes},
		{cachemgr.TargetNodeIndex, wantNodeIndexEntries, wantNodeIndexBytes},
		{cachemgr.TargetTmp, wantTmpEntries, wantTmpBytes},
	}

	if len(report.Areas) != len(want) {
		t.Fatalf("len(Areas) = %d, want %d", len(report.Areas), len(want))
	}

	var wantTotal int64
	for i, w := range want {
		got := report.Areas[i]
		if got.Target != w.target || got.Entries != w.entries || got.Bytes != w.bytes {
			t.Errorf("Areas[%d] = %+v, want target=%s entries=%d bytes=%d", i, got, w.target, w.entries, w.bytes)
		}
		wantTotal += w.bytes
	}
	if report.TotalBytes != wantTotal {
		t.Fatalf("TotalBytes = %d, want %d", report.TotalBytes, wantTotal)
	}

	// Verify JSON tags match spec.
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("json.Marshal(report) error: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal error: %v", err)
	}
	for _, key := range []string{"cache_dir", "areas", "total_bytes"} {
		if _, ok := decoded[key]; !ok {
			t.Errorf("StatusReport JSON missing key %q: %s", key, raw)
		}
	}
}

func TestStatusNodeIndexSidecarOnly(t *testing.T) {
	for _, suffix := range []string{"", ".meta", ".etag"} {
		t.Run("only_"+suffix, func(t *testing.T) {
			cfg := newTestConfig(t)
			m := cachemgr.NewManager(cfg)
			payload := bytes.Repeat([]byte("x"), 77)
			writeTestFile(t, cfg.NodeIndexCacheFile()+suffix, payload)

			report, err := m.Status()
			if err != nil {
				t.Fatalf("Status() error: %v", err)
			}
			var got cachemgr.AreaStatus
			for _, a := range report.Areas {
				if a.Target == cachemgr.TargetNodeIndex {
					got = a
				}
			}
			if got.Entries != 1 || got.Bytes != int64(len(payload)) {
				t.Fatalf("node-index status = %+v, want entries=1 bytes=%d", got, len(payload))
			}
		})
	}
}

func TestStatusSymlinksNotFollowed(t *testing.T) {
	cfg := newTestConfig(t)
	m := cachemgr.NewManager(cfg)

	externalDir := t.TempDir()
	extFile := filepath.Join(externalDir, "huge.bin")
	writeTestFile(t, extFile, bytes.Repeat([]byte("X"), 16384))
	extSubDir := filepath.Join(externalDir, "ext-subdir")
	writeTestFile(t, filepath.Join(extSubDir, "nested.bin"), bytes.Repeat([]byte("Y"), 32768))

	// Real files with known sizes inside cache areas.
	writeTestFile(t, filepath.Join(cfg.StoreDir(), "real-pkg", "index.js"), bytes.Repeat([]byte("a"), 111))
	createSymlinkOrSkip(t, extFile, filepath.Join(cfg.StoreDir(), "link-to-file"))
	createSymlinkOrSkip(t, extSubDir, filepath.Join(cfg.StoreDir(), "link-to-dir"))

	writeTestFile(t, filepath.Join(cfg.MetadataCacheDir(), "real.json"), bytes.Repeat([]byte("b"), 222))
	createSymlinkOrSkip(t, extFile, filepath.Join(cfg.MetadataCacheDir(), "sub", "nested-link"))

	// Symlink for node-index.json pointing outside cache dir.
	createSymlinkOrSkip(t, extFile, cfg.NodeIndexCacheFile())

	// Entire target directory (tmp) is a symlink pointing outside cache dir.
	createSymlinkOrSkip(t, extSubDir, cfg.TmpDir())

	report, err := m.Status()
	if err != nil {
		t.Fatalf("Status() error: %v", err)
	}

	byTarget := make(map[cachemgr.Target]cachemgr.AreaStatus, len(report.Areas))
	for _, a := range report.Areas {
		byTarget[a.Target] = a
	}

	if got := byTarget[cachemgr.TargetStore]; got.Bytes != 111 {
		t.Errorf("store bytes = %d, want 111 (external symlink targets must not be counted)", got.Bytes)
	}
	if got := byTarget[cachemgr.TargetMetadata]; got.Bytes != 222 {
		t.Errorf("metadata bytes = %d, want 222 (nested symlink target must not be counted)", got.Bytes)
	}
	if got := byTarget[cachemgr.TargetNodeIndex]; got.Entries != 1 || got.Bytes != 0 {
		t.Errorf("node-index = %+v, want entries=1 bytes=0 for symlink", got)
	}
	if got := byTarget[cachemgr.TargetTmp]; got.Entries != 0 || got.Bytes != 0 {
		t.Errorf("symlinked tmp dir = %+v, want entries=0 bytes=0", got)
	}
	if report.TotalBytes != 111+222 {
		t.Fatalf("TotalBytes = %d, want %d", report.TotalBytes, 111+222)
	}
}

func TestStatusInvalidPathTypes(t *testing.T) {
	t.Run("directory target is a regular file", func(t *testing.T) {
		cfg := newTestConfig(t)
		m := cachemgr.NewManager(cfg)
		writeTestFile(t, cfg.MetadataCacheDir(), []byte("not-a-dir"))

		if _, err := m.Status(); err == nil {
			t.Fatal("expected error when metadata cache path is a regular file")
		}
	})

	t.Run("node-index path is a directory", func(t *testing.T) {
		cfg := newTestConfig(t)
		m := cachemgr.NewManager(cfg)
		if err := os.MkdirAll(cfg.NodeIndexCacheFile(), 0o755); err != nil {
			t.Fatalf("mkdir node-index dir: %v", err)
		}

		if _, err := m.Status(); err == nil {
			t.Fatal("expected error when node-index cache path is a directory")
		}
	})
}

func TestCleanDryRunDoesNotMutate(t *testing.T) {
	cfg := newTestConfig(t)
	m := cachemgr.NewManager(cfg)

	metaFile := filepath.Join(cfg.MetadataCacheDir(), "pkg.json")
	storeFile := filepath.Join(cfg.StoreDir(), "pkg@1.0.0", "index.js")
	xFile := filepath.Join(cfg.XCacheDir(), "env1", "marker")
	nodeIndex := cfg.NodeIndexCacheFile()
	nodeIndexMeta := cfg.NodeIndexCacheFile() + ".meta"
	tmpFile := filepath.Join(cfg.TmpDir(), "tmp.tar.gz")

	writeTestFile(t, metaFile, []byte("metadata-bytes"))
	writeTestFile(t, storeFile, []byte("store-bytes-1234"))
	writeTestFile(t, xFile, []byte("x-bytes"))
	writeTestFile(t, nodeIndex, []byte("index-json"))
	writeTestFile(t, nodeIndexMeta, []byte("index-meta"))
	writeTestFile(t, tmpFile, []byte("tmp-bytes"))

	before, err := m.Status()
	if err != nil {
		t.Fatalf("Status() before dry-run failed: %v", err)
	}

	report, err := m.Clean(nil, true)
	if err != nil {
		t.Fatalf("Clean(nil, true) failed: %v", err)
	}
	if !report.DryRun {
		t.Fatalf("CleanReport.DryRun = false, want true")
	}
	if report.FreedBytes != before.TotalBytes {
		t.Fatalf("FreedBytes = %d, want %d", report.FreedBytes, before.TotalBytes)
	}
	if len(report.Areas) != len(before.Areas) {
		t.Fatalf("len(Areas) = %d, want %d", len(report.Areas), len(before.Areas))
	}
	for i := range before.Areas {
		if report.Areas[i] != before.Areas[i] {
			t.Errorf("Areas[%d] = %+v, want %+v", i, report.Areas[i], before.Areas[i])
		}
	}

	// Verify all files remain completely untouched.
	assertFileContent(t, metaFile, []byte("metadata-bytes"))
	assertFileContent(t, storeFile, []byte("store-bytes-1234"))
	assertFileContent(t, xFile, []byte("x-bytes"))
	assertFileContent(t, nodeIndex, []byte("index-json"))
	assertFileContent(t, nodeIndexMeta, []byte("index-meta"))
	assertFileContent(t, tmpFile, []byte("tmp-bytes"))

	after, err := m.Status()
	if err != nil {
		t.Fatalf("Status() after dry-run failed: %v", err)
	}
	if after.TotalBytes != before.TotalBytes {
		t.Fatalf("Status TotalBytes changed after dry-run: got %d, want %d", after.TotalBytes, before.TotalBytes)
	}
}

func TestCleanDryRunDoesNotCreateMissingDirs(t *testing.T) {
	cfg := newTestConfig(t)
	m := cachemgr.NewManager(cfg)

	report, err := m.Clean(nil, true)
	if err != nil {
		t.Fatalf("Clean(nil, true) on empty home failed: %v", err)
	}
	if report.FreedBytes != 0 {
		t.Fatalf("FreedBytes = %d, want 0", report.FreedBytes)
	}
	assertNotExist(t, cfg.CacheDir())
	assertNotExist(t, cfg.TmpDir())
}

func TestCleanFullPreservesDirsAndNodeIndexOnlyRemovesIndexFiles(t *testing.T) {
	cfg := newTestConfig(t)
	m := cachemgr.NewManager(cfg)

	// Pre-create directory targets with explicit 0o755 permissions.
	dirTargets := []string{
		cfg.MetadataCacheDir(),
		cfg.StoreDir(),
		cfg.XCacheDir(),
		cfg.TmpDir(),
	}
	for _, d := range dirTargets {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
		if runtime.GOOS != "windows" {
			if err := os.Chmod(d, 0o755); err != nil {
				t.Fatalf("chmod %s: %v", d, err)
			}
		}
	}

	writeTestFile(t, filepath.Join(cfg.MetadataCacheDir(), "a.json"), bytes.Repeat([]byte("a"), 100))
	writeTestFile(t, filepath.Join(cfg.StoreDir(), "pkg@1.0.0", "readonly.txt"), bytes.Repeat([]byte("b"), 250))
	if runtime.GOOS != "windows" {
		// Verify read-only files inside cached packages are cleaned safely.
		roFile := filepath.Join(cfg.StoreDir(), "pkg@1.0.0", "readonly.txt")
		roDir := filepath.Join(cfg.StoreDir(), "pkg@1.0.0")
		if err := os.Chmod(roFile, 0o444); err != nil {
			t.Fatalf("chmod roFile: %v", err)
		}
		if err := os.Chmod(roDir, 0o555); err != nil {
			t.Fatalf("chmod roDir: %v", err)
		}
	}
	writeTestFile(t, filepath.Join(cfg.XCacheDir(), "env-a", "index.js"), bytes.Repeat([]byte("c"), 150))
	writeTestFile(t, cfg.NodeIndexCacheFile(), bytes.Repeat([]byte("d"), 300))
	writeTestFile(t, cfg.NodeIndexCacheFile()+".meta", bytes.Repeat([]byte("e"), 40))
	writeTestFile(t, cfg.NodeIndexCacheFile()+".etag", bytes.Repeat([]byte("f"), 20))
	writeTestFile(t, filepath.Join(cfg.TmpDir(), "tmp-work", "blob"), bytes.Repeat([]byte("g"), 80))

	// Sibling file in cache/ must not be deleted by node-index clean.
	siblingFile := filepath.Join(cfg.CacheDir(), "keep-me.txt")
	writeTestFile(t, siblingFile, []byte("keep-sibling"))

	before, err := m.Status()
	if err != nil {
		t.Fatalf("Status() before clean failed: %v", err)
	}

	report, err := m.Clean(nil, false)
	if err != nil {
		t.Fatalf("Clean(nil, false) failed: %v", err)
	}
	if report.DryRun {
		t.Fatalf("CleanReport.DryRun = true, want false")
	}
	if report.FreedBytes != before.TotalBytes {
		t.Fatalf("FreedBytes = %d, want %d", report.FreedBytes, before.TotalBytes)
	}

	// Verify directory targets still exist, are empty, and preserve 0o755 mode.
	for _, d := range dirTargets {
		info, err := os.Lstat(d)
		if err != nil {
			t.Fatalf("dir %s missing after clean: %v", d, err)
		}
		if !info.IsDir() {
			t.Fatalf("%s is not a directory after clean", d)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o755 {
			t.Errorf("dir %s perm = %#o, want 0755", d, info.Mode().Perm())
		}
		entries, err := os.ReadDir(d)
		if err != nil {
			t.Fatalf("ReadDir(%s) failed: %v", d, err)
		}
		if len(entries) != 0 {
			t.Errorf("dir %s not empty after clean: %d entries", d, len(entries))
		}
	}

	// Verify node-index files are gone while unrelated sibling in cache/ survives.
	assertNotExist(t, cfg.NodeIndexCacheFile())
	assertNotExist(t, cfg.NodeIndexCacheFile()+".meta")
	assertNotExist(t, cfg.NodeIndexCacheFile()+".etag")
	assertFileContent(t, siblingFile, []byte("keep-sibling"))

	// Subsequent Status() must report 0 entries and 0 bytes across all 5 areas.
	after, err := m.Status()
	if err != nil {
		t.Fatalf("Status() after clean failed: %v", err)
	}
	if after.TotalBytes != 0 {
		t.Fatalf("after.TotalBytes = %d, want 0", after.TotalBytes)
	}
	for _, a := range after.Areas {
		if a.Entries != 0 || a.Bytes != 0 {
			t.Errorf("after clean area %s = {Entries:%d Bytes:%d}, want {0, 0}", a.Target, a.Entries, a.Bytes)
		}
	}
}

func TestCleanNonExistentCreatesEmptyDirs(t *testing.T) {
	cfg := newTestConfig(t)
	m := cachemgr.NewManager(cfg)

	report, err := m.Clean(nil, false)
	if err != nil {
		t.Fatalf("Clean(nil, false) on non-existent dirs failed: %v", err)
	}
	if report.FreedBytes != 0 {
		t.Fatalf("FreedBytes = %d, want 0", report.FreedBytes)
	}
	for _, d := range []string{cfg.MetadataCacheDir(), cfg.StoreDir(), cfg.XCacheDir(), cfg.TmpDir()} {
		info, err := os.Lstat(d)
		if err != nil || !info.IsDir() {
			t.Errorf("expected empty directory %s to exist after clean, err=%v", d, err)
		}
	}
	assertNotExist(t, cfg.NodeIndexCacheFile())
}

func TestCleanPartialTargetsLeavesOtherAreasIntact(t *testing.T) {
	cfg := newTestConfig(t)
	m := cachemgr.NewManager(cfg)

	metaFile := filepath.Join(cfg.MetadataCacheDir(), "pkg.json")
	storeFile := filepath.Join(cfg.StoreDir(), "pkg@1.0.0", "index.js")
	xFile := filepath.Join(cfg.XCacheDir(), "env-1", "run.js")
	nodeIndex := cfg.NodeIndexCacheFile()
	nodeIndexEtag := cfg.NodeIndexCacheFile() + ".etag"
	tmpFile := filepath.Join(cfg.TmpDir(), "partial.tmp")

	writeTestFile(t, metaFile, bytes.Repeat([]byte("m"), 100))
	writeTestFile(t, storeFile, bytes.Repeat([]byte("s"), 200))
	writeTestFile(t, xFile, bytes.Repeat([]byte("x"), 300))
	writeTestFile(t, nodeIndex, bytes.Repeat([]byte("n"), 400))
	writeTestFile(t, nodeIndexEtag, bytes.Repeat([]byte("e"), 50))
	writeTestFile(t, tmpFile, bytes.Repeat([]byte("t"), 600))

	// Include duplicate target to verify Clean deduplicates cleanly.
	report, err := m.Clean([]cachemgr.Target{
		cachemgr.TargetMetadata,
		cachemgr.TargetNodeIndex,
		cachemgr.TargetMetadata,
	}, false)
	if err != nil {
		t.Fatalf("partial Clean failed: %v", err)
	}

	if len(report.Areas) != 2 {
		t.Fatalf("len(report.Areas) = %d, want 2 (%+v)", len(report.Areas), report.Areas)
	}
	if report.Areas[0].Target != cachemgr.TargetMetadata || report.Areas[1].Target != cachemgr.TargetNodeIndex {
		t.Fatalf("unexpected target order: %+v", report.Areas)
	}
	if report.FreedBytes != 100+400+50 {
		t.Fatalf("FreedBytes = %d, want %d", report.FreedBytes, 100+400+50)
	}

	// Targeted areas are cleaned.
	assertNotExist(t, metaFile)
	assertNotExist(t, nodeIndex)
	assertNotExist(t, nodeIndexEtag)

	// Non-targeted areas remain intact.
	assertFileContent(t, storeFile, bytes.Repeat([]byte("s"), 200))
	assertFileContent(t, xFile, bytes.Repeat([]byte("x"), 300))
	assertFileContent(t, tmpFile, bytes.Repeat([]byte("t"), 600))

	// Verify CleanReport JSON serialization.
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("json.Marshal(CleanReport) error: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal error: %v", err)
	}
	for _, key := range []string{"dry_run", "areas", "freed_bytes"} {
		if _, ok := decoded[key]; !ok {
			t.Errorf("CleanReport JSON missing key %q: %s", key, raw)
		}
	}
}

func TestCleanSymlinkSafetyAndErrors(t *testing.T) {
	t.Run("symlinks inside cache do not delete external targets", func(t *testing.T) {
		cfg := newTestConfig(t)
		m := cachemgr.NewManager(cfg)

		extDir := t.TempDir()
		extFile := filepath.Join(extDir, "important.txt")
		extNested := filepath.Join(extDir, "subdir", "data.txt")
		writeTestFile(t, extFile, []byte("precious-file"))
		writeTestFile(t, extNested, []byte("precious-nested"))

		storeLinkFile := filepath.Join(cfg.StoreDir(), "link-file")
		storeLinkDir := filepath.Join(cfg.StoreDir(), "link-dir")
		createSymlinkOrSkip(t, extFile, storeLinkFile)
		createSymlinkOrSkip(t, filepath.Join(extDir, "subdir"), storeLinkDir)
		createSymlinkOrSkip(t, extFile, cfg.NodeIndexCacheFile())

		if _, err := m.Clean(nil, false); err != nil {
			t.Fatalf("Clean(nil, false) failed: %v", err)
		}

		// Symlinks inside cache are removed.
		assertNotExist(t, storeLinkFile)
		assertNotExist(t, storeLinkDir)
		assertNotExist(t, cfg.NodeIndexCacheFile())

		// External files and directories remain completely intact.
		assertFileContent(t, extFile, []byte("precious-file"))
		assertFileContent(t, extNested, []byte("precious-nested"))
	})

	t.Run("refuses to clean symlinked target directory", func(t *testing.T) {
		cfg := newTestConfig(t)
		m := cachemgr.NewManager(cfg)

		extDir := t.TempDir()
		extFile := filepath.Join(extDir, "do-not-delete.txt")
		writeTestFile(t, extFile, []byte("safe"))
		createSymlinkOrSkip(t, extDir, cfg.StoreDir())

		if _, err := m.Clean([]cachemgr.Target{cachemgr.TargetStore}, false); err == nil {
			t.Fatal("expected error when target directory itself is a symlink")
		}
		assertFileContent(t, extFile, []byte("safe"))
	})

	t.Run("invalid config and invalid target errors", func(t *testing.T) {
		if _, err := (*cachemgr.Manager)(nil).Clean(nil, false); err == nil {
			t.Fatal("expected error for nil manager")
		}
		if _, err := cachemgr.NewManager(nil).Clean(nil, false); err == nil {
			t.Fatal("expected error for nil config")
		}
		if _, err := cachemgr.NewManager(&config.Config{Home: ""}).Clean(nil, false); err == nil {
			t.Fatal("expected error for empty home")
		}

		cfg := newTestConfig(t)
		m := cachemgr.NewManager(cfg)
		metaFile := filepath.Join(cfg.MetadataCacheDir(), "keep.json")
		writeTestFile(t, metaFile, []byte("keep"))

		_, err := m.Clean([]cachemgr.Target{cachemgr.Target("toolchains")}, false)
		if err == nil {
			t.Fatal("expected error for unknown target")
		}
		for _, valid := range cachemgr.AllTargets {
			if !strings.Contains(err.Error(), string(valid)) {
				t.Errorf("error %q missing valid target %q", err.Error(), valid)
			}
		}
		assertFileContent(t, metaFile, []byte("keep"))
	})

	t.Run("non-directory target path and directory node-index return errors", func(t *testing.T) {
		cfg := newTestConfig(t)
		m := cachemgr.NewManager(cfg)
		writeTestFile(t, cfg.XCacheDir(), []byte("file-not-dir"))
		if _, err := m.Clean([]cachemgr.Target{cachemgr.TargetX}, false); err == nil {
			t.Fatal("expected error when x cache dir is a regular file")
		}

		cfg2 := newTestConfig(t)
		m2 := cachemgr.NewManager(cfg2)
		if err := os.MkdirAll(cfg2.NodeIndexCacheFile(), 0o755); err != nil {
			t.Fatalf("mkdir node-index: %v", err)
		}
		if _, err := m2.Clean([]cachemgr.Target{cachemgr.TargetNodeIndex}, false); err == nil {
			t.Fatal("expected error when node-index path is a directory")
		}
	})
}

func TestCleanStrictProtection(t *testing.T) {
	cfg := newTestConfig(t)
	m := cachemgr.NewManager(cfg)

	protectedFiles := map[string][]byte{
		filepath.Join(cfg.ToolchainsDir(), "node-v22.14.0-linux-x64", "bin", "node"):                          []byte("fake-node-binary"),
		filepath.Join(cfg.ToolchainsDir(), "node-v22.14.0-linux-x64", "lib", "node_modules", "npm", "cli.js"): []byte("fake-npm-cli"),
		cfg.GlobalManifestFile(): []byte("[[packages]]\nname = \"tsx\"\n"),
		filepath.Join(cfg.GlobalPackagesDir(), "tsx", "node_modules", "tsx", "index.js"): []byte("global-tsx"),
		filepath.Join(cfg.BinDir(), "n1"):                                                []byte("n1-bin"),
		filepath.Join(cfg.BinDir(), "node"):                                              []byte("node-shim"),
		filepath.Join(cfg.BinDir(), "npm"):                                               []byte("npm-shim"),
		filepath.Join(cfg.BinDir(), "npx"):                                               []byte("npx-shim"),
		filepath.Join(cfg.BinDir(), "n1x"):                                               []byte("n1x-shim"),
		cfg.DefaultVersionFile():                                                         []byte("22.14.0\n"),
	}
	for p, data := range protectedFiles {
		writeTestFile(t, p, data)
	}

	// Populate all 5 managed cache areas.
	writeTestFile(t, filepath.Join(cfg.MetadataCacheDir(), "lodash.json"), []byte("meta"))
	writeTestFile(t, filepath.Join(cfg.StoreDir(), "lodash@4.17.21", "index.js"), []byte("store"))
	writeTestFile(t, filepath.Join(cfg.XCacheDir(), "env", "index.js"), []byte("x"))
	writeTestFile(t, cfg.NodeIndexCacheFile(), []byte("[]"))
	writeTestFile(t, cfg.NodeIndexCacheFile()+".meta", []byte("{}"))
	writeTestFile(t, cfg.NodeIndexCacheFile()+".etag", []byte("\"etag\""))
	writeTestFile(t, filepath.Join(cfg.TmpDir(), "stage", "tmp.bin"), []byte("tmp"))

	report, err := m.Clean(nil, false)
	if err != nil {
		t.Fatalf("full Clean failed: %v", err)
	}
	if report.FreedBytes == 0 {
		t.Fatal("expected non-zero FreedBytes from full clean")
	}

	// Every protected file must remain untouched with exact original bytes.
	for p, want := range protectedFiles {
		assertFileContent(t, p, want)
	}
}

func TestCleanStoreHardlinkSafety(t *testing.T) {
	cfg := newTestConfig(t)
	m := cachemgr.NewManager(cfg)

	storeContent := []byte("module.exports = function hello() { return 'hardlinked'; };\n")
	storeFile := filepath.Join(cfg.StoreDir(), "demo@1.0.0", "index.js")
	writeTestFile(t, storeFile, storeContent)

	// Create a separate project outside N1_HOME with a hardlink into store.
	projectDir := t.TempDir()
	projectFile := filepath.Join(projectDir, "node_modules", "demo", "index.js")
	if err := os.MkdirAll(filepath.Dir(projectFile), 0o755); err != nil {
		t.Fatalf("mkdir project node_modules: %v", err)
	}
	if err := os.Link(storeFile, projectFile); err != nil {
		t.Fatalf("os.Link(%s, %s) failed: %v", storeFile, projectFile, err)
	}

	storeInfo, err := os.Stat(storeFile)
	if err != nil {
		t.Fatalf("stat storeFile: %v", err)
	}
	projectInfo, err := os.Stat(projectFile)
	if err != nil {
		t.Fatalf("stat projectFile: %v", err)
	}
	if !os.SameFile(storeInfo, projectInfo) {
		t.Fatal("expected storeFile and projectFile to share the same underlying file before clean")
	}

	report, err := m.Clean([]cachemgr.Target{cachemgr.TargetStore}, false)
	if err != nil {
		t.Fatalf("Clean(store) failed: %v", err)
	}
	if report.FreedBytes != int64(len(storeContent)) {
		t.Fatalf("FreedBytes = %d, want %d", report.FreedBytes, len(storeContent))
	}

	// Store entry is gone, but hardlinked project node_modules file survives intact.
	assertNotExist(t, storeFile)
	assertFileContent(t, projectFile, storeContent)
}

func TestFormatBytes(t *testing.T) {
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
	)

	cases := []struct {
		in   int64
		want string
	}{
		{in: -1024, want: "0 B"},
		{in: -1, want: "0 B"},
		{in: 0, want: "0 B"},
		{in: 1, want: "1 B"},
		{in: 512, want: "512 B"},
		{in: kib - 1, want: "1023 B"},
		{in: kib, want: "1.0 KiB"},
		{in: 1536, want: "1.5 KiB"},
		{in: mib, want: "1.0 MiB"},
		{in: int64(84.5 * float64(mib)), want: "84.5 MiB"},
		{in: gib, want: "1.0 GiB"},
		{in: int64(2.5 * float64(gib)), want: "2.5 GiB"},
	}

	for _, tc := range cases {
		if got := cachemgr.FormatBytes(tc.in); got != tc.want {
			t.Errorf("FormatBytes(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestFormatStatusText(t *testing.T) {
	if got := cachemgr.FormatStatusText(nil); got != "" {
		t.Fatalf("FormatStatusText(nil) = %q, want empty string", got)
	}

	report := &cachemgr.StatusReport{
		CacheDir: "/home/user/.n1/cache",
		Areas: []cachemgr.AreaStatus{
			{Target: cachemgr.TargetMetadata, Path: "/home/user/.n1/cache/metadata", Entries: 48, Bytes: 1258291},
			{Target: cachemgr.TargetStore, Path: "/home/user/.n1/cache/store", Entries: 112, Bytes: 88604672},
			{Target: cachemgr.TargetX, Path: "/home/user/.n1/cache/x", Entries: 3, Bytes: 12687770},
			{Target: cachemgr.TargetNodeIndex, Path: "/home/user/.n1/cache/node-index.json", Entries: 1, Bytes: 421888},
			{Target: cachemgr.TargetTmp, Path: "/home/user/.n1/tmp", Entries: 0, Bytes: 0},
		},
		TotalBytes: 1258291 + 88604672 + 12687770 + 421888,
	}

	out := cachemgr.FormatStatusText(report)

	wantSubstrings := []string{
		"Cache root: /home/user/.n1/cache",
		"Target",
		"Entries",
		"Size",
		"Path",
		"metadata",
		"48",
		"1.2 MiB",
		"/home/user/.n1/cache/metadata",
		"store",
		"112",
		"84.5 MiB",
		"/home/user/.n1/cache/store",
		"node-index",
		"412.0 KiB",
		"/home/user/.n1/cache/node-index.json",
		"tmp",
		"0 B",
		"/home/user/.n1/tmp",
		"Total: " + cachemgr.FormatBytes(report.TotalBytes),
	}
	for _, sub := range wantSubstrings {
		if !strings.Contains(out, sub) {
			t.Errorf("FormatStatusText output missing %q:\n%s", sub, out)
		}
	}

	// Verify Path column starts at the same character offset on header and all rows.
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var headerPathIdx int
	for _, line := range lines {
		if strings.HasPrefix(line, "Target") {
			headerPathIdx = strings.Index(line, "Path")
			break
		}
	}
	if headerPathIdx <= 0 {
		t.Fatalf("could not find table header in output:\n%s", out)
	}
	for _, area := range report.Areas {
		var found bool
		for _, line := range lines {
			if strings.HasPrefix(line, string(area.Target)) {
				found = true
				if gotIdx := strings.Index(line, area.Path); gotIdx != headerPathIdx {
					t.Errorf("misaligned Path column for %s: got index %d, want %d\n%s", area.Target, gotIdx, headerPathIdx, out)
				}
			}
		}
		if !found {
			t.Errorf("missing row for target %s in output:\n%s", area.Target, out)
		}
	}
}

func TestFormatCleanText(t *testing.T) {
	if got := cachemgr.FormatCleanText(nil); got != "" {
		t.Fatalf("FormatCleanText(nil) = %q, want empty string", got)
	}

	t.Run("dry-run multiple entries", func(t *testing.T) {
		out := cachemgr.FormatCleanText(&cachemgr.CleanReport{
			DryRun: true,
			Areas: []cachemgr.AreaStatus{
				{Target: cachemgr.TargetMetadata, Path: "/cache/metadata", Entries: 2, Bytes: 2048},
				{Target: cachemgr.TargetTmp, Path: "/tmp", Entries: 3, Bytes: 1024},
			},
			FreedBytes: 3072,
		})
		for _, want := range []string{
			"Dry run (no files removed):",
			"metadata",
			"2.0 KiB",
			"tmp",
			"1.0 KiB",
			"Would free: 3.0 KiB (5 entries)",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("dry-run output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("dry-run single entry uses singular", func(t *testing.T) {
		out := cachemgr.FormatCleanText(&cachemgr.CleanReport{
			DryRun: true,
			Areas: []cachemgr.AreaStatus{
				{Target: cachemgr.TargetNodeIndex, Path: "/cache/node-index.json", Entries: 1, Bytes: 512},
			},
			FreedBytes: 512,
		})
		if !strings.Contains(out, "Would free: 512 B (1 entry)") {
			t.Errorf("expected singular entry label in dry-run output:\n%s", out)
		}
	})

	t.Run("real clean multiple entries", func(t *testing.T) {
		out := cachemgr.FormatCleanText(&cachemgr.CleanReport{
			DryRun: false,
			Areas: []cachemgr.AreaStatus{
				{Target: cachemgr.TargetStore, Path: "/cache/store", Entries: 4, Bytes: 2 * 1024 * 1024},
			},
			FreedBytes: 2 * 1024 * 1024,
		})
		for _, want := range []string{
			"Cleaned cache:",
			"store",
			"2.0 MiB",
			"Freed: 2.0 MiB (4 entries)",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("clean output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("real clean single entry and zero entries", func(t *testing.T) {
		single := cachemgr.FormatCleanText(&cachemgr.CleanReport{
			DryRun: false,
			Areas: []cachemgr.AreaStatus{
				{Target: cachemgr.TargetNodeIndex, Path: "/cache/node-index.json", Entries: 1, Bytes: 1024},
			},
			FreedBytes: 1024,
		})
		if !strings.Contains(single, "Freed: 1.0 KiB (1 entry)") {
			t.Errorf("expected singular entry label:\n%s", single)
		}

		zero := cachemgr.FormatCleanText(&cachemgr.CleanReport{
			DryRun: false,
			Areas: []cachemgr.AreaStatus{
				{Target: cachemgr.TargetTmp, Path: "/tmp", Entries: 0, Bytes: 0},
			},
			FreedBytes: 0,
		})
		if !strings.Contains(zero, "Freed: 0 B (0 entries)") {
			t.Errorf("expected plural zero entries label:\n%s", zero)
		}
	})
}
