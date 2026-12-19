package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func (r *Runner) checkOnline(ctx context.Context) CheckResult {
	res := CheckResult{
		ID:   "online",
		Name: "Network",
	}

	client := r.httpClient()
	mirrorBase := strings.TrimRight(strings.TrimSpace(r.Config.NodeMirror), "/")
	registryBase := strings.TrimRight(strings.TrimSpace(r.Config.Registry), "/")

	mirrorLatency, mirrorErr := r.probeNodeMirror(ctx, client, mirrorBase)
	registryLatency, registryErr := r.probeRegistry(ctx, client, registryBase)

	if mirrorErr == nil && registryErr == nil {
		res.Status = StatusOK
		res.Message = fmt.Sprintf("Node mirror (%s, %s) and npm registry (%s, %s) are reachable",
			mirrorBase, formatLatency(mirrorLatency),
			registryBase, formatLatency(registryLatency))
		return res
	}

	var failures []string
	if mirrorErr != nil {
		failures = append(failures, fmt.Sprintf("node mirror: %v", mirrorErr))
	} else {
		failures = append(failures, fmt.Sprintf("node mirror OK (%s)", formatLatency(mirrorLatency)))
	}
	if registryErr != nil {
		failures = append(failures, fmt.Sprintf("npm registry: %v", registryErr))
	} else {
		failures = append(failures, fmt.Sprintf("npm registry OK (%s)", formatLatency(registryLatency)))
	}

	res.Status = StatusFail
	res.Message = fmt.Sprintf("Connectivity check failed: %s", strings.Join(failures, "; "))
	res.Hint = "Check network connectivity, proxy settings, N1_NODE_MIRROR, and N1_REGISTRY"
	return res
}

func (r *Runner) probeNodeMirror(ctx context.Context, client *http.Client, mirrorBase string) (time.Duration, error) {
	if mirrorBase == "" {
		return 0, errors.New("N1_NODE_MIRROR URL is empty")
	}

	endpoint := mirrorBase + "/index.json"
	start := r.now()

	statusCode, err := doHTTPProbe(ctx, client, http.MethodHead, endpoint, nil)
	if err != nil {
		return r.now().Sub(start), fmt.Errorf("HEAD %s: %w", endpoint, err)
	}
	if statusCode >= 200 && statusCode < 400 {
		return r.now().Sub(start), nil
	}

	// Some mirrors reject HEAD requests; fall back to a ranged GET with bounded body drain.
	if statusCode == http.StatusMethodNotAllowed || statusCode == http.StatusNotImplemented || statusCode == http.StatusForbidden {
		headers := map[string]string{"Range": "bytes=0-0"}
		getCode, getErr := doHTTPProbe(ctx, client, http.MethodGet, endpoint, headers)
		if getErr != nil {
			return r.now().Sub(start), fmt.Errorf("GET %s: %w", endpoint, getErr)
		}
		if getCode >= 200 && getCode < 400 {
			return r.now().Sub(start), nil
		}
		return r.now().Sub(start), fmt.Errorf("GET %s returned HTTP %d", endpoint, getCode)
	}

	return r.now().Sub(start), fmt.Errorf("HEAD %s returned HTTP %d", endpoint, statusCode)
}

func (r *Runner) probeRegistry(ctx context.Context, client *http.Client, registryBase string) (time.Duration, error) {
	if registryBase == "" {
		return 0, errors.New("N1_REGISTRY URL is empty")
	}

	pingURL := registryBase + "/-/ping"
	start := r.now()

	statusCode, err := doHTTPProbe(ctx, client, http.MethodGet, pingURL, nil)
	if err != nil {
		return r.now().Sub(start), fmt.Errorf("GET %s: %w", pingURL, err)
	}
	if statusCode == http.StatusOK {
		return r.now().Sub(start), nil
	}

	// Fall back to HEAD on registry root when /-/ping is unsupported.
	if statusCode == http.StatusNotFound || statusCode == http.StatusMethodNotAllowed || statusCode == http.StatusNotImplemented {
		rootURL := registryBase + "/"
		headCode, headErr := doHTTPProbe(ctx, client, http.MethodHead, rootURL, nil)
		if headErr != nil {
			return r.now().Sub(start), fmt.Errorf("HEAD %s: %w", rootURL, headErr)
		}
		if headCode >= 200 && headCode < 400 {
			return r.now().Sub(start), nil
		}
		return r.now().Sub(start), fmt.Errorf("HEAD %s returned HTTP %d", rootURL, headCode)
	}

	return r.now().Sub(start), fmt.Errorf("GET %s returned HTTP %d", pingURL, statusCode)
}

func doHTTPProbe(ctx context.Context, client *http.Client, method, url string, headers map[string]string) (int, error) {
	probeCtx, cancel := context.WithTimeout(ctx, defaultOnlineTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(probeCtx, method, url, nil)
	if err != nil {
		return 0, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxProbeDrainBytes))
		_ = resp.Body.Close()
	}()

	return resp.StatusCode, nil
}

func formatLatency(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Millisecond {
		return "<1ms"
	}
	return fmt.Sprintf("%dms", d.Milliseconds())
}
