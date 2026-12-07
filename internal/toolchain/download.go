package toolchain

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const maxSHASUMSBytes = 4 << 20 // 4 MiB

// DownloadAndInstall downloads, verifies, extracts, and atomically installs a
// Node.js toolchain into toolchainsDir, returning the final installed directory path.
func DownloadAndInstall(
	ctx context.Context,
	client *http.Client,
	mirrorURL, version string,
	platform Platform,
	toolchainsDir, tmpDir string,
) (string, error) {
	return DownloadAndInstallWithProgress(ctx, client, mirrorURL, version, platform, toolchainsDir, tmpDir, nil)
}

// DownloadAndInstallWithProgress downloads, verifies, extracts, and atomically
// installs a Node.js toolchain into toolchainsDir, reporting download progress
// and verification/extraction stages to progress when non-nil.
func DownloadAndInstallWithProgress(
	ctx context.Context,
	client *http.Client,
	mirrorURL, version string,
	platform Platform,
	toolchainsDir, tmpDir string,
	progress ProgressReporter,
) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if client == nil {
		client = http.DefaultClient
	}

	mirror := strings.TrimRight(strings.TrimSpace(mirrorURL), "/")
	if mirror == "" {
		return "", errors.New("mirror URL must not be empty")
	}
	if strings.TrimSpace(toolchainsDir) == "" {
		return "", errors.New("toolchains directory must not be empty")
	}
	if strings.TrimSpace(tmpDir) == "" {
		return "", errors.New("tmp directory must not be empty")
	}

	ver, err := normalizeVersion(version)
	if err != nil {
		return "", err
	}

	distName, err := platform.DistDirName(ver)
	if err != nil {
		return "", err
	}
	archiveName, err := platform.ArchiveFilename(ver)
	if err != nil {
		return "", err
	}
	archiveExt, err := platform.ArchiveExt()
	if err != nil {
		return "", err
	}

	finalDir := filepath.Join(toolchainsDir, distName)
	nodeRelPath := platform.NodeBinaryRelPath()
	finalNodeBin := filepath.Join(finalDir, nodeRelPath)

	// Fast path: already installed.
	if fileExistsNonDir(finalNodeBin) {
		return finalDir, nil
	}

	if err := os.MkdirAll(toolchainsDir, 0o755); err != nil {
		return "", fmt.Errorf("create toolchains directory %s: %w", toolchainsDir, err)
	}
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return "", fmt.Errorf("create tmp directory %s: %w", tmpDir, err)
	}

	stageDir, err := os.MkdirTemp(tmpDir, "node-dl-*")
	if err != nil {
		return "", fmt.Errorf("create staging directory in %s: %w", tmpDir, err)
	}
	defer os.RemoveAll(stageDir)

	shasumsURL := fmt.Sprintf("%s/v%s/SHASUMS256.txt", mirror, ver)
	shasumsBody, err := fetchText(ctx, client, shasumsURL, maxSHASUMSBytes)
	if err != nil {
		return "", fmt.Errorf("fetch SHASUMS256.txt: %w", err)
	}

	sums := ParseSHASUMS256(shasumsBody)
	expectedHash, ok := sums[archiveName]
	if !ok {
		return "", fmt.Errorf("checksum entry for %s not found in %s", archiveName, shasumsURL)
	}

	archiveURL := fmt.Sprintf("%s/v%s/%s", mirror, ver, archiveName)
	archiveFile := filepath.Join(stageDir, archiveName)
	if err := downloadToFile(ctx, client, archiveURL, archiveFile, "Downloading Node.js v"+ver, progress); err != nil {
		return "", fmt.Errorf("download %s: %w", archiveName, err)
	}

	if progress != nil {
		progress.Stage("Verifying SHA-256...")
	}
	if err := VerifyFileSHA256(archiveFile, expectedHash); err != nil {
		return "", fmt.Errorf("verify %s: %w", archiveName, err)
	}

	if progress != nil {
		progress.Stage("Extracting Node.js v" + ver + "...")
	}
	extractRoot := filepath.Join(stageDir, "extract")
	switch archiveExt {
	case ".tar.gz":
		err = ExtractTarGz(archiveFile, extractRoot)
	case ".zip":
		err = ExtractZip(archiveFile, extractRoot)
	default:
		err = fmt.Errorf("unsupported archive extension %q", archiveExt)
	}
	if err != nil {
		return "", fmt.Errorf("extract %s: %w", archiveName, err)
	}

	extractedDir, err := locateExtractedDir(extractRoot, distName, nodeRelPath)
	if err != nil {
		return "", err
	}

	if err := os.Rename(extractedDir, finalDir); err != nil {
		if fileExistsNonDir(finalNodeBin) {
			return finalDir, nil
		}
		return "", fmt.Errorf("install toolchain to %s: %w", finalDir, err)
	}

	return finalDir, nil
}

func locateExtractedDir(extractRoot, distName, nodeRelPath string) (string, error) {
	standardDir := filepath.Join(extractRoot, distName)
	if fileExistsNonDir(filepath.Join(standardDir, nodeRelPath)) {
		return standardDir, nil
	}
	if fileExistsNonDir(filepath.Join(extractRoot, nodeRelPath)) {
		return extractRoot, nil
	}
	return "", fmt.Errorf("extracted archive missing expected node binary %q", nodeRelPath)
}

func fileExistsNonDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func fetchText(ctx context.Context, client *http.Client, url string, maxBytes int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("create request for %s: %w", url, err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: unexpected HTTP status %s", url, resp.Status)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return "", fmt.Errorf("read response body from %s: %w", url, err)
	}
	if int64(len(data)) > maxBytes {
		return "", fmt.Errorf("response body from %s exceeds limit of %d bytes", url, maxBytes)
	}
	return string(data), nil
}

type progressReader struct {
	r          io.Reader
	downloaded int64
	total      int64
	progress   ProgressReporter
}

func (p *progressReader) Read(buf []byte) (int, error) {
	n, err := p.r.Read(buf)
	if n > 0 {
		p.downloaded += int64(n)
		p.progress.UpdateDownload(p.downloaded, p.total)
	}
	return n, err
}

func downloadToFile(ctx context.Context, client *http.Client, url, destPath, label string, progress ProgressReporter) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("create request for %s: %w", url, err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: unexpected HTTP status %s", url, resp.Status)
	}

	f, err := os.Create(destPath)
	if err != nil {
		return fmt.Errorf("create file %s: %w", destPath, err)
	}

	var reader io.Reader = resp.Body
	if progress != nil {
		progress.StartDownload(label, resp.ContentLength)
		reader = &progressReader{
			r:        resp.Body,
			total:    resp.ContentLength,
			progress: progress,
		}
	}

	written, copyErr := io.Copy(f, reader)
	closeErr := f.Close()
	if copyErr != nil {
		if progress != nil {
			progress.AbortDownload()
		}
		return fmt.Errorf("write %s: %w", destPath, copyErr)
	}
	if closeErr != nil {
		if progress != nil {
			progress.AbortDownload()
		}
		return fmt.Errorf("close %s: %w", destPath, closeErr)
	}
	if progress != nil {
		progress.FinishDownload(written, resp.ContentLength)
	}
	return nil
}
