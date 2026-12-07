package toolchain_test

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tako-dayo8/n1/internal/toolchain"
)

func TestFormatBytes(t *testing.T) {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)

	tests := []struct {
		name string
		in   int64
		want string
	}{
		{name: "negative clamped to zero", in: -1, want: "0 B"},
		{name: "large negative clamped to zero", in: -99999, want: "0 B"},
		{name: "zero bytes", in: 0, want: "0 B"},
		{name: "small bytes", in: 512, want: "512 B"},
		{name: "just under 1 KB", in: kb - 1, want: "1023 B"},
		{name: "exact 1 KB", in: kb, want: "1.0 KB"},
		{name: "fractional KB", in: 1536, want: "1.5 KB"},
		{name: "just under 1 MB", in: mb - 1, want: "1024.0 KB"},
		{name: "exact 1 MB", in: mb, want: "1.0 MB"},
		{name: "fractional MB", in: 42*mb + 614*kb, want: "42.6 MB"},
		{name: "exact 1 GB", in: gb, want: "1.0 GB"},
		{name: "fractional GB", in: 2*gb + 512*mb, want: "2.5 GB"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := toolchain.FormatBytes(tc.in)
			if got != tc.want {
				t.Errorf("FormatBytes(%d) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestNewProgressReporter(t *testing.T) {
	t.Run("returns nil for nil writer", func(t *testing.T) {
		if got := toolchain.NewProgressReporter(nil); got != nil {
			t.Fatalf("NewProgressReporter(nil) = %#v, want nil", got)
		}
		if got := toolchain.NewTerminalProgressReporter(nil, true); got != nil {
			t.Fatalf("NewTerminalProgressReporter(nil, true) = %#v, want nil", got)
		}
		if got := toolchain.NewTerminalProgressReporter(nil, false); got != nil {
			t.Fatalf("NewTerminalProgressReporter(nil, false) = %#v, want nil", got)
		}
	})

	t.Run("auto-detects non-TTY for bytes.Buffer", func(t *testing.T) {
		var buf bytes.Buffer
		rep := toolchain.NewProgressReporter(&buf)
		if rep == nil {
			t.Fatal("NewProgressReporter(&buf) = nil, want non-nil reporter")
		}
		rep.StartDownload("Downloading Node.js v22.11.0", 2048)
		rep.UpdateDownload(1024, 2048)
		rep.FinishDownload(2048, 2048)

		out := buf.String()
		if strings.Contains(out, "\r") || strings.Contains(out, "\033") {
			t.Errorf("expected non-TTY output without carriage return or ANSI escapes, got %q", out)
		}
		if !strings.Contains(out, "Downloading Node.js v22.11.0 (2.0 KB)...\n") {
			t.Errorf("unexpected start line in output: %q", out)
		}
		if !strings.Contains(out, "Downloaded Node.js v22.11.0 (2.0 KB)\n") {
			t.Errorf("unexpected finish line in output: %q", out)
		}
	})
}

func TestTerminalProgressReporter_TTY(t *testing.T) {
	t.Run("known totalBytes renders bar, percent, bytes, ANSI clear, clamps over-100%, and Finish ends with newline", func(t *testing.T) {
		var buf bytes.Buffer
		rep := toolchain.NewTerminalProgressReporter(&buf, true)

		rep.StartDownload("Downloading Node.js v22.11.0", 2048)
		startOut := buf.String()
		if !strings.HasPrefix(startOut, "\r") {
			t.Errorf("StartDownload TTY output should start with \\r, got %q", startOut)
		}
		if !strings.Contains(startOut, "Downloading Node.js v22.11.0 [") {
			t.Errorf("StartDownload TTY output missing label/bar, got %q", startOut)
		}
		if !strings.Contains(startOut, "  0%") {
			t.Errorf("StartDownload TTY output missing 0%%, got %q", startOut)
		}
		if !strings.Contains(startOut, "(0 B / 2.0 KB)") {
			t.Errorf("StartDownload TTY output missing byte counts, got %q", startOut)
		}
		if !strings.HasSuffix(startOut, "\033[K") {
			t.Errorf("StartDownload TTY output should end with \\033[K, got %q", startOut)
		}

		// Wait past throttle window so UpdateDownload renders a mid-progress bar.
		time.Sleep(95 * time.Millisecond)
		buf.Reset()
		rep.UpdateDownload(1024, 2048)
		midOut := buf.String()
		if !strings.HasPrefix(midOut, "\r") || !strings.HasSuffix(midOut, "\033[K") {
			t.Errorf("UpdateDownload mid output missing \\r or \\033[K: %q", midOut)
		}
		if !strings.Contains(midOut, " 50%") {
			t.Errorf("UpdateDownload mid output missing 50%%: %q", midOut)
		}
		if !strings.Contains(midOut, "(1.0 KB / 2.0 KB)") {
			t.Errorf("UpdateDownload mid output missing byte counts: %q", midOut)
		}
		if !strings.Contains(midOut, "=") || !strings.Contains(midOut, ">") {
			t.Errorf("UpdateDownload mid output missing progress bar characters: %q", midOut)
		}

		// Wait past throttle window and verify downloaded > totalBytes clamps to 100%.
		time.Sleep(95 * time.Millisecond)
		buf.Reset()
		rep.UpdateDownload(4096, 2048)
		overOut := buf.String()
		if !strings.Contains(overOut, "100%") {
			t.Errorf("UpdateDownload(4096, 2048) should clamp at 100%%, got %q", overOut)
		}
		if strings.Contains(overOut, "200%") {
			t.Errorf("UpdateDownload(4096, 2048) must not exceed 100%%, got %q", overOut)
		}
		if !strings.Contains(overOut, "[========================]") {
			t.Errorf("UpdateDownload(4096, 2048) expected full bar, got %q", overOut)
		}

		// FinishDownload renders 100% bar and ends with newline.
		buf.Reset()
		rep.FinishDownload(2048, 2048)
		finOut := buf.String()
		if !strings.HasPrefix(finOut, "\r") {
			t.Errorf("FinishDownload TTY output should start with \\r, got %q", finOut)
		}
		if !strings.Contains(finOut, "100%") || !strings.Contains(finOut, "[========================]") {
			t.Errorf("FinishDownload TTY output missing 100%% full bar: %q", finOut)
		}
		if !strings.Contains(finOut, "(2.0 KB / 2.0 KB)") {
			t.Errorf("FinishDownload TTY output missing byte counts: %q", finOut)
		}
		if !strings.HasSuffix(finOut, "\033[K\n") {
			t.Errorf("FinishDownload TTY output should end with \\033[K\\n, got %q", finOut)
		}

		// Stage writes a clean line terminated by newline.
		buf.Reset()
		rep.Stage("Verifying SHA-256...")
		if got := buf.String(); got != "Verifying SHA-256...\n" {
			t.Errorf("Stage() = %q, want %q", got, "Verifying SHA-256...\n")
		}
	})

	t.Run("AbortDownload writes newline when active and is no-op when inactive", func(t *testing.T) {
		var buf bytes.Buffer
		rep := toolchain.NewTerminalProgressReporter(&buf, true)

		// Inactive before StartDownload -> no-op.
		rep.AbortDownload()
		if buf.Len() != 0 {
			t.Fatalf("AbortDownload while inactive wrote %q, want empty", buf.String())
		}

		// Active after StartDownload -> writes newline once.
		rep.StartDownload("Downloading Node.js v22.11.0", 4096)
		buf.Reset()
		rep.AbortDownload()
		if got := buf.String(); got != "\n" {
			t.Fatalf("AbortDownload while active wrote %q, want %q", got, "\n")
		}

		// Second AbortDownload after already aborted -> no-op.
		buf.Reset()
		rep.AbortDownload()
		if buf.Len() != 0 {
			t.Fatalf("second AbortDownload wrote %q, want empty", buf.String())
		}

		// AbortDownload after FinishDownload -> no-op.
		rep.StartDownload("Downloading Node.js v22.11.0", 4096)
		rep.FinishDownload(4096, 4096)
		buf.Reset()
		rep.AbortDownload()
		if buf.Len() != 0 {
			t.Fatalf("AbortDownload after FinishDownload wrote %q, want empty", buf.String())
		}
	})

	t.Run("unknown totalBytes <= 0 renders ellipsis format", func(t *testing.T) {
		for _, total := range []int64{-1, 0} {
			t.Run(fmt.Sprintf("total_%d", total), func(t *testing.T) {
				var buf bytes.Buffer
				rep := toolchain.NewTerminalProgressReporter(&buf, true)

				rep.StartDownload("Downloading Node.js v22.11.0", total)
				startOut := buf.String()
				if !strings.HasPrefix(startOut, "\r") || !strings.HasSuffix(startOut, "\033[K") {
					t.Errorf("StartDownload unknown total missing \\r or \\033[K: %q", startOut)
				}
				if !strings.Contains(startOut, "...") || !strings.Contains(startOut, "0 B") {
					t.Errorf("StartDownload unknown total expected '...' and '0 B', got %q", startOut)
				}
				if strings.Contains(startOut, "%") {
					t.Errorf("StartDownload unknown total should not render percentage, got %q", startOut)
				}

				time.Sleep(95 * time.Millisecond)
				buf.Reset()
				rep.UpdateDownload(2048, total)
				updOut := buf.String()
				if !strings.Contains(updOut, "...") || !strings.Contains(updOut, "2.0 KB") {
					t.Errorf("UpdateDownload unknown total expected '...' and '2.0 KB', got %q", updOut)
				}

				buf.Reset()
				rep.FinishDownload(4096, total)
				finOut := buf.String()
				if !strings.Contains(finOut, "...") || !strings.Contains(finOut, "4.0 KB") {
					t.Errorf("FinishDownload unknown total expected '...' and '4.0 KB', got %q", finOut)
				}
				if !strings.HasSuffix(finOut, "\033[K\n") {
					t.Errorf("FinishDownload unknown total should end with \\033[K\\n, got %q", finOut)
				}
			})
		}
	})

	t.Run("Stage while active closes active progress line with newline first", func(t *testing.T) {
		var buf bytes.Buffer
		rep := toolchain.NewTerminalProgressReporter(&buf, true)

		rep.StartDownload("Downloading Node.js v22.11.0", 1024)
		buf.Reset()
		rep.Stage("Verifying SHA-256...")
		if got := buf.String(); got != "\nVerifying SHA-256...\n" {
			t.Errorf("Stage while active = %q, want %q", got, "\nVerifying SHA-256...\n")
		}
	})
}

func TestTerminalProgressReporter_NonTTY(t *testing.T) {
	t.Run("emits clean Downloading, Downloaded, Verifying, Extracting lines with zero CR and ANSI", func(t *testing.T) {
		var buf bytes.Buffer
		rep := toolchain.NewTerminalProgressReporter(&buf, false)

		rep.StartDownload("Downloading Node.js v22.11.0", 2048)
		rep.UpdateDownload(512, 2048)
		rep.UpdateDownload(1024, 2048)
		rep.FinishDownload(2048, 2048)
		rep.Stage("Verifying SHA-256...")
		rep.Stage("Extracting Node.js v22.11.0...")

		out := buf.String()
		if strings.Contains(out, "\r") {
			t.Errorf("non-TTY output must not contain \\r, got %q", out)
		}
		if strings.Contains(out, "\033") {
			t.Errorf("non-TTY output must not contain ANSI escape \\033, got %q", out)
		}

		want := strings.Join([]string{
			"Downloading Node.js v22.11.0 (2.0 KB)...",
			"Downloaded Node.js v22.11.0 (2.0 KB)",
			"Verifying SHA-256...",
			"Extracting Node.js v22.11.0...",
			"",
		}, "\n")
		if out != want {
			t.Errorf("non-TTY output =\n%q\nwant:\n%q", out, want)
		}
	})

	t.Run("unknown totalBytes and AbortDownload in non-TTY mode", func(t *testing.T) {
		var buf bytes.Buffer
		rep := toolchain.NewTerminalProgressReporter(&buf, false)

		rep.StartDownload("Downloading Node.js v22.11.0", -1)
		rep.UpdateDownload(1024, -1)
		rep.AbortDownload()

		out := buf.String()
		if strings.Contains(out, "\r") || strings.Contains(out, "\033") {
			t.Errorf("non-TTY output must not contain \\r or \\033, got %q", out)
		}
		want := "Downloading Node.js v22.11.0...\n"
		if out != want {
			t.Errorf("non-TTY unknown-size aborted output = %q, want %q", out, want)
		}
	})
}

type recordingProgressReporter struct {
	mu             sync.Mutex
	events         []string
	startLabel     string
	startTotal     int64
	updateCalls    int
	lastDownloaded int64
	finishCalls    int
	finishBytes    int64
	finishTotal    int64
	abortCalls     int
	stages         []string
}

func (r *recordingProgressReporter) StartDownload(label string, totalBytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, "start:"+label)
	r.startLabel = label
	r.startTotal = totalBytes
}

func (r *recordingProgressReporter) UpdateDownload(downloaded, totalBytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.updateCalls == 0 {
		r.events = append(r.events, "update")
	}
	r.updateCalls++
	r.lastDownloaded = downloaded
}

func (r *recordingProgressReporter) FinishDownload(downloaded, totalBytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, "finish")
	r.finishCalls++
	r.finishBytes = downloaded
	r.finishTotal = totalBytes
}

func (r *recordingProgressReporter) AbortDownload() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, "abort")
	r.abortCalls++
}

func (r *recordingProgressReporter) Stage(message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, "stage:"+message)
	r.stages = append(r.stages, message)
}

func TestDownloadAndInstallWithProgress(t *testing.T) {
	platform := toolchain.Platform{GOOS: "linux", GOARCH: "amd64"}
	const ver = "22.11.0"
	distDir, err := platform.DistDirName(ver)
	if err != nil {
		t.Fatalf("DistDirName: %v", err)
	}
	archiveName, err := platform.ArchiveFilename(ver)
	if err != nil {
		t.Fatalf("ArchiveFilename: %v", err)
	}

	buildValidArchive := func(t *testing.T) ([]byte, string) {
		t.Helper()
		archivePath := filepath.Join(t.TempDir(), archiveName)
		writeTarGz(t, archivePath, []tarEntry{
			{Name: distDir + "/", Typeflag: tar.TypeDir, Mode: 0o755},
			{Name: distDir + "/bin/", Typeflag: tar.TypeDir, Mode: 0o755},
			{Name: distDir + "/bin/node", Typeflag: tar.TypeReg, Mode: 0o755, Body: "#!/bin/sh\necho v22.11.0\n"},
		})
		data, err := os.ReadFile(archivePath)
		if err != nil {
			t.Fatalf("read archive: %v", err)
		}
		return data, sha256HexBytes(data)
	}

	t.Run("fresh install reports Start, Update, Finish, Verifying, Extracting; fast-path already-installed emits zero output", func(t *testing.T) {
		archiveBytes, sum := buildValidArchive(t)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v" + ver + "/SHASUMS256.txt":
				_, _ = fmt.Fprintf(w, "%s  %s\n", sum, archiveName)
			case "/v" + ver + "/" + archiveName:
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(archiveBytes)))
				_, _ = w.Write(archiveBytes)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		toolchainsDir := filepath.Join(t.TempDir(), "toolchains")
		tmpDir := filepath.Join(t.TempDir(), "tmp")

		rec := &recordingProgressReporter{}
		gotDir, err := toolchain.DownloadAndInstallWithProgress(
			context.Background(), srv.Client(), srv.URL, ver, platform, toolchainsDir, tmpDir, rec,
		)
		if err != nil {
			t.Fatalf("DownloadAndInstallWithProgress(fresh) error = %v", err)
		}
		wantDir := filepath.Join(toolchainsDir, distDir)
		if gotDir != wantDir {
			t.Fatalf("installed dir = %q, want %q", gotDir, wantDir)
		}

		if rec.startLabel != "Downloading Node.js v"+ver {
			t.Errorf("startLabel = %q, want %q", rec.startLabel, "Downloading Node.js v"+ver)
		}
		if rec.startTotal != int64(len(archiveBytes)) {
			t.Errorf("startTotal = %d, want %d", rec.startTotal, len(archiveBytes))
		}
		if rec.updateCalls == 0 {
			t.Errorf("expected at least 1 UpdateDownload call, got 0")
		}
		if rec.lastDownloaded != int64(len(archiveBytes)) {
			t.Errorf("lastDownloaded = %d, want %d", rec.lastDownloaded, len(archiveBytes))
		}
		if rec.finishCalls != 1 || rec.finishBytes != int64(len(archiveBytes)) || rec.finishTotal != int64(len(archiveBytes)) {
			t.Errorf("finish = (calls=%d, bytes=%d, total=%d), want (1, %d, %d)",
				rec.finishCalls, rec.finishBytes, rec.finishTotal, len(archiveBytes), len(archiveBytes))
		}
		if rec.abortCalls != 0 {
			t.Errorf("abortCalls = %d, want 0", rec.abortCalls)
		}

		wantEvents := []string{
			"start:Downloading Node.js v" + ver,
			"update",
			"finish",
			"stage:Verifying SHA-256...",
			"stage:Extracting Node.js v" + ver + "...",
		}
		if len(rec.events) != len(wantEvents) {
			t.Fatalf("events = %v, want %v", rec.events, wantEvents)
		}
		for i := range wantEvents {
			if rec.events[i] != wantEvents[i] {
				t.Errorf("events[%d] = %q, want %q (all=%v)", i, rec.events[i], wantEvents[i], rec.events)
			}
		}

		// Fast path: already installed must emit ZERO events and ZERO output.
		rec2 := &recordingProgressReporter{}
		gotDir2, err := toolchain.DownloadAndInstallWithProgress(
			context.Background(), srv.Client(), srv.URL, ver, platform, toolchainsDir, tmpDir, rec2,
		)
		if err != nil {
			t.Fatalf("DownloadAndInstallWithProgress(fast-path) error = %v", err)
		}
		if gotDir2 != wantDir {
			t.Fatalf("fast-path dir = %q, want %q", gotDir2, wantDir)
		}
		if len(rec2.events) != 0 {
			t.Errorf("expected ZERO progress events on fast-path already-installed, got %v", rec2.events)
		}

		var buf bytes.Buffer
		if _, err := toolchain.DownloadAndInstallWithProgress(
			context.Background(), srv.Client(), srv.URL, ver, platform, toolchainsDir, tmpDir,
			toolchain.NewTerminalProgressReporter(&buf, false),
		); err != nil {
			t.Fatalf("DownloadAndInstallWithProgress(fast-path terminal reporter) error = %v", err)
		}
		if buf.Len() != 0 {
			t.Errorf("expected ZERO output on fast-path already-installed, got %q", buf.String())
		}
	})

	t.Run("download stream failure invokes AbortDownload and skips Finish and Stages", func(t *testing.T) {
		archiveBytes, sum := buildValidArchive(t)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v" + ver + "/SHASUMS256.txt":
				_, _ = fmt.Fprintf(w, "%s  %s\n", sum, archiveName)
			case "/v" + ver + "/" + archiveName:
				// Advertise larger Content-Length than written and abruptly close connection
				// so io.Copy returns an unexpected EOF error mid-download.
				hj, ok := w.(http.Hijacker)
				if !ok {
					http.Error(w, "hijack unsupported", http.StatusInternalServerError)
					return
				}
				conn, rw, err := hj.Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = fmt.Fprintf(rw, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nContent-Type: application/octet-stream\r\n\r\n", len(archiveBytes)+4096)
				_, _ = rw.Write(archiveBytes[:min(16, len(archiveBytes))])
				_ = rw.Flush()
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		toolchainsDir := filepath.Join(t.TempDir(), "toolchains")
		tmpDir := filepath.Join(t.TempDir(), "tmp")

		rec := &recordingProgressReporter{}
		_, err := toolchain.DownloadAndInstallWithProgress(
			context.Background(), srv.Client(), srv.URL, ver, platform, toolchainsDir, tmpDir, rec,
		)
		if err == nil {
			t.Fatal("expected download error on truncated HTTP response, got nil")
		}
		if rec.startLabel != "Downloading Node.js v"+ver {
			t.Errorf("expected StartDownload to be called, got startLabel=%q", rec.startLabel)
		}
		if rec.abortCalls != 1 {
			t.Errorf("abortCalls = %d, want 1 (events=%v)", rec.abortCalls, rec.events)
		}
		if rec.finishCalls != 0 {
			t.Errorf("finishCalls = %d, want 0", rec.finishCalls)
		}
		if len(rec.stages) != 0 {
			t.Errorf("expected no Stage calls after download abort, got %v", rec.stages)
		}
		assertDirEmpty(t, tmpDir)
	})
}
