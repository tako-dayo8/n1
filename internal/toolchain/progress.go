package toolchain

import (
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	progressBarWidth         = 24
	progressThrottleInterval = 80 * time.Millisecond
)

// ProgressReporter receives download progress and stage notifications during
// Node.js toolchain installation.
type ProgressReporter interface {
	StartDownload(label string, totalBytes int64)
	UpdateDownload(downloaded, totalBytes int64)
	FinishDownload(downloaded, totalBytes int64)
	AbortDownload()
	Stage(message string)
}

// NewProgressReporter returns a ProgressReporter writing to w, auto-detecting
// whether w is attached to an interactive terminal (TTY). It returns nil when
// w is nil.
func NewProgressReporter(w io.Writer) ProgressReporter {
	if w == nil {
		return nil
	}
	return NewTerminalProgressReporter(w, isTerminalWriter(w))
}

// NewTerminalProgressReporter returns a ProgressReporter writing to w with
// explicit TTY vs. non-TTY formatting. It returns nil when w is nil.
func NewTerminalProgressReporter(w io.Writer, isTTY bool) ProgressReporter {
	if w == nil {
		return nil
	}
	return &terminalProgressReporter{
		w:     w,
		isTTY: isTTY,
		now:   time.Now,
	}
}

// FormatBytes formats a byte count into a human-readable string using B, KB,
// MB, or GB units (e.g. "512 B", "12.3 KB", "42.6 MB").
func FormatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case n < kb:
		return fmt.Sprintf("%d B", n)
	case n < mb:
		return fmt.Sprintf("%.1f KB", float64(n)/float64(kb))
	case n < gb:
		return fmt.Sprintf("%.1f MB", float64(n)/float64(mb))
	default:
		return fmt.Sprintf("%.1f GB", float64(n)/float64(gb))
	}
}

type terminalProgressReporter struct {
	mu        sync.Mutex
	w         io.Writer
	isTTY     bool
	label     string
	startTime time.Time
	lastDraw  time.Time
	active    bool
	now       func() time.Time
}

func (r *terminalProgressReporter) StartDownload(label string, totalBytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()

	now := r.now()
	r.label = label
	r.startTime = now
	r.lastDraw = now

	if !r.isTTY {
		if totalBytes > 0 {
			_, _ = fmt.Fprintf(r.w, "%s (%s)...\n", label, FormatBytes(totalBytes))
		} else {
			_, _ = fmt.Fprintf(r.w, "%s...\n", label)
		}
		return
	}

	r.renderTTYLineLocked(0, totalBytes, 0, false)
	r.active = true
}

func (r *terminalProgressReporter) UpdateDownload(downloaded, totalBytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.isTTY {
		return
	}

	now := r.now()
	if r.active && now.Sub(r.lastDraw) < progressThrottleInterval {
		return
	}
	r.lastDraw = now

	var elapsed time.Duration
	if !r.startTime.IsZero() {
		elapsed = now.Sub(r.startTime)
	}
	r.renderTTYLineLocked(downloaded, totalBytes, elapsed, false)
	r.active = true
}

func (r *terminalProgressReporter) FinishDownload(downloaded, totalBytes int64) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.isTTY {
		size := downloaded
		if size <= 0 && totalBytes > 0 {
			size = totalBytes
		}
		target := strings.TrimSpace(strings.TrimPrefix(r.label, "Downloading "))
		if target == "" {
			_, _ = fmt.Fprintf(r.w, "Downloaded (%s)\n", FormatBytes(size))
		} else {
			_, _ = fmt.Fprintf(r.w, "Downloaded %s (%s)\n", target, FormatBytes(size))
		}
		return
	}

	var elapsed time.Duration
	if !r.startTime.IsZero() {
		elapsed = r.now().Sub(r.startTime)
	}
	r.renderTTYLineLocked(downloaded, totalBytes, elapsed, true)
	_, _ = io.WriteString(r.w, "\n")
	r.active = false
}

func (r *terminalProgressReporter) AbortDownload() {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.isTTY && r.active {
		_, _ = io.WriteString(r.w, "\n")
		r.active = false
	}
}

func (r *terminalProgressReporter) Stage(message string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.isTTY && r.active {
		_, _ = io.WriteString(r.w, "\n")
		r.active = false
	}
	_, _ = fmt.Fprintf(r.w, "%s\n", message)
}

func (r *terminalProgressReporter) renderTTYLineLocked(downloaded, totalBytes int64, elapsed time.Duration, finished bool) {
	if downloaded < 0 {
		downloaded = 0
	}

	var speed string
	if downloaded > 0 && elapsed > 0 {
		bytesPerSec := float64(downloaded) / elapsed.Seconds()
		speed = formatRate(bytesPerSec)
	}

	if totalBytes > 0 {
		ratio := float64(downloaded) / float64(totalBytes)
		if finished || ratio > 1 {
			ratio = 1
		}
		if ratio < 0 {
			ratio = 0
		}
		pct := int(ratio * 100)
		bar := renderProgressBar(ratio)
		if speed != "" {
			_, _ = fmt.Fprintf(
				r.w,
				"\r%s [%s] %3d%% (%s / %s) %s\033[K",
				r.label,
				bar,
				pct,
				FormatBytes(downloaded),
				FormatBytes(totalBytes),
				speed,
			)
		} else {
			_, _ = fmt.Fprintf(
				r.w,
				"\r%s [%s] %3d%% (%s / %s)\033[K",
				r.label,
				bar,
				pct,
				FormatBytes(downloaded),
				FormatBytes(totalBytes),
			)
		}
		return
	}

	if speed != "" {
		_, _ = fmt.Fprintf(r.w, "\r%s ... %s (%s)\033[K", r.label, FormatBytes(downloaded), speed)
	} else {
		_, _ = fmt.Fprintf(r.w, "\r%s ... %s\033[K", r.label, FormatBytes(downloaded))
	}
}

func renderProgressBar(ratio float64) string {
	if ratio < 0 {
		ratio = 0
	}
	if ratio > 1 {
		ratio = 1
	}

	filled := int(ratio * float64(progressBarWidth))
	if filled >= progressBarWidth {
		return strings.Repeat("=", progressBarWidth)
	}
	if filled <= 0 {
		return strings.Repeat(" ", progressBarWidth)
	}
	return strings.Repeat("=", filled-1) + ">" + strings.Repeat(" ", progressBarWidth-filled)
}

func formatRate(bytesPerSec float64) string {
	if bytesPerSec <= 0 || math.IsNaN(bytesPerSec) || math.IsInf(bytesPerSec, 0) {
		return "0 B/s"
	}
	const (
		kb = 1024.0
		mb = 1024.0 * kb
		gb = 1024.0 * mb
	)
	switch {
	case bytesPerSec < kb:
		return fmt.Sprintf("%.0f B/s", bytesPerSec)
	case bytesPerSec < mb:
		return fmt.Sprintf("%.1f KB/s", bytesPerSec/kb)
	case bytesPerSec < gb:
		return fmt.Sprintf("%.1f MB/s", bytesPerSec/mb)
	default:
		return fmt.Sprintf("%.1f GB/s", bytesPerSec/gb)
	}
}

func isTerminalWriter(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok || f == nil {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}
