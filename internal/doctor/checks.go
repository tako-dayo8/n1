package doctor

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"

	"github.com/tako-dayo8/n1/internal/cachemgr"
	"github.com/tako-dayo8/n1/internal/config"
	"github.com/tako-dayo8/n1/internal/globalpkg"
	"github.com/tako-dayo8/n1/internal/lockfile"
	"github.com/tako-dayo8/n1/internal/project"
	"github.com/tako-dayo8/n1/internal/shim"
	"github.com/tako-dayo8/n1/internal/toolchain"
)

func (r *Runner) checkHome(fix bool) CheckResult {
	res := CheckResult{
		ID:   "home",
		Name: "N1_HOME",
	}

	missing, notDir, unwritable, statErrs := inspectHomeDirs(r.Config)
	if len(missing) == 0 && len(notDir) == 0 && len(unwritable) == 0 && len(statErrs) == 0 {
		res.Status = StatusOK
		res.Message = fmt.Sprintf("N1_HOME directories are healthy (%s)", r.Config.Home)
		return res
	}

	if fix && len(missing) > 0 {
		fixErr := r.Config.EnsureDirs()
		missingAfter, notDirAfter, unwritableAfter, statErrsAfter := inspectHomeDirs(r.Config)
		if fixErr == nil && len(missingAfter) == 0 && len(notDirAfter) == 0 && len(unwritableAfter) == 0 && len(statErrsAfter) == 0 {
			res.Status = StatusFixed
			res.Message = fmt.Sprintf("Created missing N1_HOME directories (%s)", r.Config.Home)
			return res
		}
		res.Status = StatusFail
		res.Message = formatHomeFailure(missingAfter, notDirAfter, unwritableAfter, statErrsAfter, fixErr)
		res.Hint = homeFailureHint(missingAfter, notDirAfter, unwritableAfter)
		return res
	}

	res.Status = StatusFail
	res.Message = formatHomeFailure(missing, notDir, unwritable, statErrs, nil)
	res.Hint = homeFailureHint(missing, notDir, unwritable)
	return res
}

func requiredHomeDirs(cfg *config.Config) []string {
	return []string{
		cfg.Home,
		cfg.BinDir(),
		cfg.ToolchainsDir(),
		cfg.CacheDir(),
		cfg.MetadataCacheDir(),
		cfg.StoreDir(),
		cfg.XCacheDir(),
		cfg.TmpDir(),
		cfg.GlobalDir(),
		cfg.GlobalPackagesDir(),
	}
}

func inspectHomeDirs(cfg *config.Config) (missing, notDir, unwritable, statErrs []string) {
	for _, dir := range requiredHomeDirs(cfg) {
		info, err := os.Stat(dir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				missing = append(missing, dir)
			} else {
				statErrs = append(statErrs, fmt.Sprintf("%s (%v)", dir, err))
			}
			continue
		}
		if !info.IsDir() {
			notDir = append(notDir, dir)
			continue
		}
		if err := checkDirWritable(dir); err != nil {
			unwritable = append(unwritable, fmt.Sprintf("%s (%v)", dir, err))
		}
	}
	return missing, notDir, unwritable, statErrs
}

func checkDirWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".n1-doctor-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	closeErr := f.Close()
	removeErr := os.Remove(name)
	if closeErr != nil {
		return closeErr
	}
	if removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
		return removeErr
	}
	return nil
}

func formatHomeFailure(missing, notDir, unwritable, statErrs []string, fixErr error) string {
	var parts []string
	if len(missing) > 0 {
		parts = append(parts, fmt.Sprintf("missing %d %s (%s)",
			len(missing), pluralize(len(missing), "directory", "directories"), strings.Join(missing, ", ")))
	}
	if len(notDir) > 0 {
		parts = append(parts, fmt.Sprintf("not a directory: %s", strings.Join(notDir, ", ")))
	}
	if len(unwritable) > 0 {
		parts = append(parts, fmt.Sprintf("not writable: %s", strings.Join(unwritable, ", ")))
	}
	if len(statErrs) > 0 {
		parts = append(parts, fmt.Sprintf("stat error: %s", strings.Join(statErrs, ", ")))
	}
	if len(parts) == 0 && fixErr != nil {
		return fmt.Sprintf("Failed to ensure N1_HOME directories: %v", fixErr)
	}
	return fmt.Sprintf("N1_HOME directory issues: %s", strings.Join(parts, "; "))
}

func homeFailureHint(missing, notDir, unwritable []string) string {
	if len(notDir) > 0 {
		return `Remove or rename conflicting non-directory paths and re-run "n1 doctor --fix"`
	}
	if len(unwritable) > 0 {
		return "Check filesystem permissions for N1_HOME directories"
	}
	if len(missing) > 0 {
		return `Run "n1 doctor --fix" or "n1 setup" to create missing directories`
	}
	return `Check N1_HOME path and permissions, then re-run "n1 doctor"`
}

func (r *Runner) checkPath() CheckResult {
	res := CheckResult{
		ID:   "path",
		Name: "PATH",
	}

	binDir := r.Config.BinDir()
	isWin := r.platform().GOOS == "windows"
	if !pathContainsDir(r.pathEnv(), binDir, isWin) {
		res.Status = StatusWarn
		res.Message = fmt.Sprintf("%s is not on PATH", binDir)
		res.Hint = `Run "n1 setup" to add it to your shell profile, or prepend it to PATH`
		return res
	}

	var shadowed []string
	var notFound []string
	for _, name := range shim.ShimNames {
		resolved, err := r.lookPath(name)
		if err != nil {
			notFound = append(notFound, name)
			continue
		}
		if !sameDirPath(parentDirForCompare(resolved, isWin), binDir, isWin) {
			shadowed = append(shadowed, fmt.Sprintf("%s -> %s", name, resolved))
		}
	}

	if len(shadowed) > 0 {
		msg := fmt.Sprintf("%s is on PATH, but other executables take precedence: %s", binDir, strings.Join(shadowed, ", "))
		if len(notFound) > 0 {
			msg = fmt.Sprintf("%s (not found on PATH: %s)", msg, strings.Join(notFound, ", "))
		}
		res.Status = StatusWarn
		res.Message = msg
		res.Hint = fmt.Sprintf("Place %s earlier in your PATH ahead of competing installations", binDir)
		return res
	}

	if len(notFound) > 0 {
		res.Status = StatusWarn
		res.Message = fmt.Sprintf("%s is on PATH, but shims were not found via PATH: %s", binDir, strings.Join(notFound, ", "))
		res.Hint = `Run "n1 doctor --fix" or "n1 setup" to install missing shims`
		return res
	}

	res.Status = StatusOK
	res.Message = fmt.Sprintf("%s precedes other node/npm installations on PATH", binDir)
	return res
}

func pathContainsDir(pathEnv, targetDir string, isWindows bool) bool {
	if strings.TrimSpace(pathEnv) == "" || strings.TrimSpace(targetDir) == "" {
		return false
	}
	for _, entry := range splitPathList(pathEnv, isWindows) {
		cleaned := strings.TrimSpace(entry)
		if isWindows {
			cleaned = strings.Trim(cleaned, `"`)
		}
		if cleaned == "" {
			continue
		}
		if sameDirPath(cleaned, targetDir, isWindows) {
			return true
		}
	}
	return false
}

func splitPathList(pathEnv string, isWindows bool) []string {
	if strings.TrimSpace(pathEnv) == "" {
		return nil
	}
	if !isWindows {
		return strings.Split(pathEnv, ":")
	}

	var parts []string
	var cur strings.Builder
	inQuotes := false
	for i := 0; i < len(pathEnv); i++ {
		ch := pathEnv[i]
		if ch == '"' {
			inQuotes = !inQuotes
			continue
		}
		if ch == ';' && !inQuotes {
			parts = append(parts, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	parts = append(parts, cur.String())
	return parts
}

func parentDirForCompare(p string, isWindows bool) string {
	trimmed := strings.TrimSpace(p)
	if !isWindows {
		return filepath.Dir(trimmed)
	}
	trimmed = strings.Trim(trimmed, `"`)
	if trimmed == "" {
		return ""
	}
	if isWindowsVolumePath(trimmed) {
		norm := normalizeWindowsVolumePath(trimmed)
		vol, rest := splitWindowsVolume(norm)
		dir := path.Dir(rest)
		if dir == "." {
			return vol + "/"
		}
		if !strings.HasPrefix(dir, "/") {
			dir = "/" + dir
		}
		return vol + dir
	}
	return path.Dir(strings.ReplaceAll(trimmed, `\`, "/"))
}

func sameDirPath(a, b string, isWindows bool) bool {
	ca := normalizePathForCompare(a, isWindows)
	cb := normalizePathForCompare(b, isWindows)
	if comparePathStrings(ca, cb, isWindows) {
		return true
	}

	if runtime.GOOS != "windows" && (isWindowsVolumePath(a) || isWindowsVolumePath(b)) {
		return false
	}

	ra, errA := filepath.EvalSymlinks(ca)
	rb, errB := filepath.EvalSymlinks(cb)
	if errA == nil && errB == nil {
		if comparePathStrings(normalizePathForCompare(ra, isWindows), normalizePathForCompare(rb, isWindows), isWindows) {
			return true
		}
	}

	fiA, statErrA := os.Stat(ca)
	fiB, statErrB := os.Stat(cb)
	if statErrA == nil && statErrB == nil {
		return os.SameFile(fiA, fiB)
	}
	return false
}

func normalizePathForCompare(p string, isWindows bool) string {
	trimmed := strings.TrimSpace(p)
	if isWindows {
		trimmed = strings.Trim(trimmed, `"`)
	}
	if trimmed == "" {
		return ""
	}
	if isWindows {
		if isWindowsVolumePath(trimmed) {
			return normalizeWindowsVolumePath(trimmed)
		}
		slashed := strings.ReplaceAll(trimmed, `\`, "/")
		if runtime.GOOS == "windows" {
			if abs, err := filepath.Abs(trimmed); err == nil {
				return normalizeWindowsVolumePath(abs)
			}
		} else if !strings.HasPrefix(slashed, "/") {
			if abs, err := filepath.Abs(slashed); err == nil {
				slashed = strings.ReplaceAll(abs, `\`, "/")
			}
		}
		return path.Clean(slashed)
	}
	if abs, err := filepath.Abs(trimmed); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(trimmed)
}

func isWindowsVolumePath(p string) bool {
	trimmed := strings.Trim(strings.TrimSpace(p), `"`)
	if len(trimmed) >= 2 && trimmed[1] == ':' {
		c := trimmed[0]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return true
		}
	}
	return strings.HasPrefix(trimmed, `\\`) || strings.HasPrefix(trimmed, `//`)
}

func normalizeWindowsVolumePath(p string) string {
	slashed := strings.ReplaceAll(strings.Trim(strings.TrimSpace(p), `"`), `\`, "/")
	vol, rest := splitWindowsVolume(slashed)
	cleaned := path.Clean(rest)
	if cleaned == "." {
		return vol + "/"
	}
	if !strings.HasPrefix(cleaned, "/") {
		cleaned = "/" + cleaned
	}
	return vol + cleaned
}

func splitWindowsVolume(slashed string) (vol, rest string) {
	if len(slashed) >= 2 && slashed[1] == ':' {
		return slashed[:2], slashed[2:]
	}
	if strings.HasPrefix(slashed, "//") {
		withoutPrefix := slashed[2:]
		parts := strings.SplitN(withoutPrefix, "/", 3)
		if len(parts) >= 2 {
			vol = "//" + parts[0] + "/" + parts[1]
			if len(parts) == 3 {
				return vol, "/" + parts[2]
			}
			return vol, "/"
		}
	}
	return "", slashed
}

func comparePathStrings(a, b string, isWindows bool) bool {
	if isWindows {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func (r *Runner) checkShims(fix bool, exePath string) CheckResult {
	res := CheckResult{
		ID:   "shims",
		Name: "Shims",
	}

	if strings.TrimSpace(exePath) == "" {
		res.Status = StatusFail
		res.Message = "Cannot determine current n1 executable path"
		return res
	}
	exeInfo, err := os.Stat(exePath)
	if err != nil {
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Cannot stat current n1 executable %s: %v", exePath, err)
		return res
	}
	if !exeInfo.Mode().IsRegular() {
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Current n1 executable %s is not a regular file", exePath)
		return res
	}

	binDir := r.Config.BinDir()
	isWin := r.platform().GOOS == "windows"

	issues := inspectShims(binDir, exePath, exeInfo, isWin)
	if len(issues) == 0 {
		res.Status = StatusOK
		res.Message = fmt.Sprintf("All shims are healthy in %s (%s)", binDir, strings.Join(shim.ShimNames, ", "))
		return res
	}

	if fix {
		if _, fixErr := shim.InstallShims(binDir, exePath); fixErr != nil {
			res.Status = StatusFail
			res.Message = fmt.Sprintf("Failed to sync shims in %s: %v", binDir, fixErr)
			res.Hint = "Check permissions for N1_HOME/bin and ensure no conflicting directories exist"
			return res
		}
		remaining := inspectShims(binDir, exePath, exeInfo, isWin)
		if len(remaining) == 0 {
			res.Status = StatusFixed
			res.Message = fmt.Sprintf("Re-synced shims in %s (%s)", binDir, strings.Join(shim.ShimNames, ", "))
			return res
		}
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Shim issues remain in %s after fix: %s", binDir, strings.Join(remaining, "; "))
		res.Hint = `Run "n1 setup" to reinstall shims`
		return res
	}

	res.Status = StatusFail
	res.Message = fmt.Sprintf("Shim issues in %s: %s", binDir, strings.Join(issues, "; "))
	res.Hint = `Run "n1 doctor --fix" or "n1 setup" to re-sync shims`
	return res
}

func shimFileName(name string, isWindows bool) string {
	if isWindows {
		return name + ".exe"
	}
	return name
}

func inspectShims(binDir, exePath string, exeInfo os.FileInfo, isWindows bool) []string {
	var issues []string
	for _, name := range shim.ShimNames {
		shimPath := filepath.Join(binDir, shimFileName(name, isWindows))
		linfo, lerr := os.Lstat(shimPath)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				issues = append(issues, fmt.Sprintf("%s (missing)", name))
			} else {
				issues = append(issues, fmt.Sprintf("%s (%v)", name, lerr))
			}
			continue
		}

		if linfo.Mode()&os.ModeSymlink != 0 {
			sinfo, serr := os.Stat(shimPath)
			if serr != nil {
				issues = append(issues, fmt.Sprintf("%s (broken symlink)", name))
				continue
			}
			if sinfo.IsDir() {
				issues = append(issues, fmt.Sprintf("%s (symlink points to directory)", name))
				continue
			}
			if !os.SameFile(sinfo, exeInfo) {
				issues = append(issues, fmt.Sprintf("%s (points to different binary)", name))
			}
			continue
		}

		if linfo.IsDir() {
			issues = append(issues, fmt.Sprintf("%s (is a directory)", name))
			continue
		}

		if os.SameFile(linfo, exeInfo) {
			continue
		}
		if isWindows && linfo.Mode().IsRegular() && linfo.Size() == exeInfo.Size() {
			if same, err := filesHaveSameSHA256(shimPath, exePath); err == nil && same {
				continue
			}
		}
		issues = append(issues, fmt.Sprintf("%s (points to different binary)", name))
	}
	return issues
}

func filesHaveSameSHA256(a, b string) (bool, error) {
	ha, err := fileSHA256(a)
	if err != nil {
		return false, err
	}
	hb, err := fileSHA256(b)
	if err != nil {
		return false, err
	}
	return ha == hb, nil
}

func fileSHA256(path string) ([sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	f, err := os.Open(path)
	if err != nil {
		return zero, err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return zero, err
	}
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

func (r *Runner) checkNode(workDir string) CheckResult {
	res := CheckResult{
		ID:   "node",
		Name: "Node.js",
	}

	defaultFile := r.Config.DefaultVersionFile()
	if err := validateDefaultVersionFile(defaultFile); err != nil {
		res.Status = StatusFail
		res.Message = err.Error()
		res.Hint = `Run "n1 node use -g <version>" to set a valid global default version`
		return res
	}

	detected, err := toolchain.DetectVersionSpec(workDir, defaultFile)
	if err != nil {
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Failed to detect active Node.js version: %v", err)
		return res
	}
	if err := validateNodeVersionSpec(detected.Spec); err != nil {
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Invalid Node.js version spec %q from %s", detected.Spec, detected.Source)
		res.Hint = "Update the version file to a valid Node.js version or SemVer range"
		return res
	}

	plat := r.platform()
	mgr := toolchain.NewManager(r.Config)
	mgr.Platform = plat

	resolvedVer := r.resolveNodeOffline(detected, mgr)
	if resolvedVer == "" {
		res.Status = StatusWarn
		if detected.Source == toolchain.SourceLatestLTS {
			res.Message = "No Node.js version configured (will use latest LTS on first run)"
			res.Hint = `Run "n1 node use -g lts" or invoke "node" to download the latest LTS automatically`
		} else {
			res.Message = fmt.Sprintf("Active Node.js spec %q (source: %s) is not installed locally", detected.Spec, detected.Source)
			res.Hint = fmt.Sprintf(`It will be downloaded automatically on next execution, or run "n1 node install %s"`, detected.Spec)
		}
		return res
	}

	distName, err := plat.DistDirName(resolvedVer)
	if err != nil {
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Cannot resolve toolchain path for Node.js v%s: %v", resolvedVer, err)
		return res
	}

	tcDir := filepath.Join(r.Config.ToolchainsDir(), distName)
	dirInfo, err := os.Stat(tcDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			res.Status = StatusWarn
			res.Message = fmt.Sprintf("Active Node.js v%s (source: %s) is not installed", resolvedVer, detected.Source)
			res.Hint = fmt.Sprintf(`It will be downloaded automatically on next execution, or run "n1 node install %s"`, resolvedVer)
			return res
		}
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Cannot stat Node.js v%s directory %s: %v", resolvedVer, tcDir, err)
		return res
	}
	if !dirInfo.IsDir() {
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Node.js v%s path %s is not a directory", resolvedVer, tcDir)
		res.Hint = fmt.Sprintf(`Remove %s and reinstall with "n1 node install %s"`, tcDir, resolvedVer)
		return res
	}

	nodeBin := filepath.Join(tcDir, plat.NodeBinaryRelPath())
	if !isRegularFile(nodeBin) {
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Active Node.js v%s binary is missing at %s", resolvedVer, nodeBin)
		res.Hint = fmt.Sprintf(`Reinstall with "n1 node uninstall --force %s && n1 node install %s"`, resolvedVer, resolvedVer)
		return res
	}

	npmRel, err := plat.BundledCLIRelPath("npm")
	if err != nil {
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Cannot resolve bundled npm path for Node.js v%s: %v", resolvedVer, err)
		return res
	}
	npmCLI := filepath.Join(tcDir, npmRel)
	npmOK := isRegularFile(npmCLI)
	if !npmOK && plat.GOOS != "windows" {
		binDir := tcDir
		if relBin := plat.BinDirRelPath(); relBin != "" {
			binDir = filepath.Join(tcDir, relBin)
		}
		npmOK = isRegularFile(filepath.Join(binDir, "npm"))
	}
	if !npmOK {
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Bundled npm is missing for Node.js v%s (expected %s)", resolvedVer, npmCLI)
		res.Hint = fmt.Sprintf(`Reinstall with "n1 node uninstall --force %s && n1 node install %s"`, resolvedVer, resolvedVer)
		return res
	}

	res.Status = StatusOK
	res.Message = fmt.Sprintf("Active Node.js v%s (source: %s, installed)", resolvedVer, detected.Source)
	return res
}

func (r *Runner) resolveNodeOffline(detected *toolchain.DetectedVersion, mgr *toolchain.Manager) string {
	if exact, ok := toolchain.NormalizeExactVersion(detected.Spec); ok {
		return exact
	}
	if exactPre, ok := exactNodePrerelease(detected.Spec); ok {
		return exactPre
	}

	if cached, ok := readCachedNodeIndex(r.Config.NodeIndexCacheFile()); ok {
		if rel, err := toolchain.ResolveVersion(detected.Spec, cached); err == nil {
			return rel.CleanVersion()
		}
	}

	// Without a cached index, LTS codename/latest-LTS aliases cannot be resolved reliably,
	// but partial versions and SemVer ranges can still match locally installed toolchains.
	lower := strings.ToLower(strings.TrimSpace(detected.Spec))
	if lower == "lts" || lower == "lts/*" || strings.HasPrefix(lower, "lts/") {
		return ""
	}

	installed, err := mgr.ListInstalled()
	if err != nil || len(installed) == 0 {
		return ""
	}
	localReleases := make([]toolchain.Release, 0, len(installed))
	for _, item := range installed {
		localReleases = append(localReleases, toolchain.Release{Version: "v" + item.Version})
	}
	if rel, err := toolchain.ResolveVersion(detected.Spec, localReleases); err == nil {
		return rel.CleanVersion()
	}
	return ""
}

func validateDefaultVersionFile(path string) error {
	linfo, lerr := os.Lstat(path)
	if lerr != nil {
		if errors.Is(lerr, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("cannot stat default-version file %s: %w", path, lerr)
	}
	info, err := os.Stat(path)
	if err != nil {
		if linfo.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("default-version %s is a broken symlink", path)
		}
		return fmt.Errorf("cannot stat default-version file %s: %w", path, err)
	}
	if info.IsDir() {
		return fmt.Errorf("default-version path %s is a directory", path)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("cannot read default-version file %s: %w", path, err)
	}

	spec, found := firstNonCommentLine(string(data))
	if !found {
		return fmt.Errorf("default-version file %s is empty", path)
	}
	if err := validateNodeVersionSpec(spec); err != nil {
		return fmt.Errorf("invalid default-version %q in %s", spec, path)
	}
	return nil
}

func firstNonCommentLine(content string) (string, bool) {
	clean := strings.TrimPrefix(content, "\uFEFF")
	for _, line := range strings.Split(clean, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		return trimmed, true
	}
	return "", false
}

func validateNodeVersionSpec(spec string) error {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return errors.New("version specification is empty")
	}
	lower := strings.ToLower(trimmed)
	if slices.Contains([]string{"latest", "node", "current", "lts", "lts/*"}, lower) {
		return nil
	}
	if strings.HasPrefix(lower, "lts/") {
		codename := strings.TrimSpace(trimmed[4:])
		if codename == "" || strings.ContainsAny(codename, " \t\r\n/\\") {
			return fmt.Errorf("invalid LTS alias %q", trimmed)
		}
		return nil
	}
	if strings.ContainsAny(trimmed, "/\\") {
		return fmt.Errorf("invalid Node.js version specification %q", trimmed)
	}
	if _, ok := toolchain.NormalizeExactVersion(trimmed); ok {
		return nil
	}
	if _, ok := exactNodePrerelease(trimmed); ok {
		return nil
	}
	if isPartialNodeVersion(trimmed) {
		return nil
	}
	if _, err := semver.NewConstraint(trimmed); err == nil {
		return nil
	}
	return fmt.Errorf("invalid Node.js version specification %q", trimmed)
}

func exactNodePrerelease(spec string) (string, bool) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n<>=~^*|,!") {
		return "", false
	}
	clean := strings.TrimPrefix(trimmed, "v")
	v, err := semver.NewVersion(clean)
	if err != nil || v.Prerelease() == "" {
		return "", false
	}
	return clean, true
}

func isPartialNodeVersion(spec string) bool {
	s := strings.TrimPrefix(strings.TrimSpace(spec), "v")
	if s == "" {
		return false
	}
	parts := strings.Split(s, ".")
	if len(parts) != 1 && len(parts) != 2 {
		return false
	}
	for _, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return false
		}
		if _, err := strconv.ParseUint(part, 10, 64); err != nil {
			return false
		}
	}
	return true
}

func readCachedNodeIndex(path string) ([]toolchain.Release, bool) {
	if strings.TrimSpace(path) == "" {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, false
	}
	var releases []toolchain.Release
	if err := json.Unmarshal(trimmed, &releases); err != nil {
		return nil, false
	}
	return releases, len(releases) > 0
}

type fixableGlobalBin struct {
	pkgName string
	pkgDir  string
	cmd     string
}

func (r *Runner) checkGlobal(fix bool) CheckResult {
	res := CheckResult{
		ID:   "global",
		Name: "Global packages",
	}

	entries, err := globalpkg.NewManager(r.Config).List()
	if err != nil {
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Global packages manifest is invalid: %v", err)
		res.Hint = fmt.Sprintf(`Fix or remove %s and reinstall global packages with "n1 add -g <pkg>"`, r.Config.GlobalManifestFile())
		return res
	}
	if len(entries) == 0 {
		res.Status = StatusOK
		res.Message = "No global packages installed"
		return res
	}

	isWin := r.platform().GOOS == "windows"
	unfixable, fixable := r.inspectGlobalPackages(entries, isWin)
	if len(unfixable) == 0 && len(fixable) == 0 {
		res.Status = StatusOK
		res.Message = fmt.Sprintf("%d global %s verified", len(entries), pluralize(len(entries), "package", "packages"))
		return res
	}

	if fix && len(fixable) > 0 {
		fixedCount := 0
		var fixErrs []string
		for _, fb := range fixable {
			if err := relinkGlobalBin(r.Config.BinDir(), fb.pkgDir, fb.cmd, isWin); err != nil {
				fixErrs = append(fixErrs, fmt.Sprintf("%s (%s): %v", fb.pkgName, fb.cmd, err))
			} else {
				fixedCount++
			}
		}

		unfixableAfter, fixableAfter := r.inspectGlobalPackages(entries, isWin)
		if len(fixErrs) == 0 && len(unfixableAfter) == 0 && len(fixableAfter) == 0 {
			res.Status = StatusFixed
			res.Message = fmt.Sprintf("Re-linked %d global %s (%d global %s verified)",
				fixedCount, pluralize(fixedCount, "binary", "binaries"),
				len(entries), pluralize(len(entries), "package", "packages"))
			return res
		}

		allIssues := append([]string{}, unfixableAfter...)
		allIssues = append(allIssues, fixErrs...)
		for _, fb := range fixableAfter {
			allIssues = append(allIssues, fmt.Sprintf("%s: exposed binary %q still broken after fix", fb.pkgName, fb.cmd))
		}
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Global package issues remain: %s", strings.Join(allIssues, "; "))
		res.Hint = `Run "n1 add -g <pkg>" to reinstall or "n1 remove -g <pkg>" to remove broken global packages`
		return res
	}

	if len(unfixable) > 0 {
		allIssues := append([]string{}, unfixable...)
		for _, fb := range fixable {
			allIssues = append(allIssues, fmt.Sprintf("%s: exposed binary %q is missing or broken", fb.pkgName, fb.cmd))
		}
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Global package issues: %s", strings.Join(allIssues, "; "))
		if len(fixable) > 0 {
			res.Hint = `Run "n1 doctor --fix" to re-link broken binaries, or "n1 add -g <pkg>" / "n1 remove -g <pkg>" for missing packages`
		} else {
			res.Hint = `Run "n1 add -g <pkg>" to reinstall or "n1 remove -g <pkg>" to remove broken global packages`
		}
		return res
	}

	issues := make([]string, 0, len(fixable))
	for _, fb := range fixable {
		issues = append(issues, fmt.Sprintf("%s (%s)", fb.pkgName, fb.cmd))
	}
	res.Status = StatusWarn
	res.Message = fmt.Sprintf("Broken or missing exposed global binaries: %s", strings.Join(issues, ", "))
	res.Hint = `Run "n1 doctor --fix" to re-link exposed global binaries`
	return res
}

func (r *Runner) inspectGlobalPackages(entries []globalpkg.InstalledEntry, isWindows bool) (unfixable []string, fixable []fixableGlobalBin) {
	packagesDir := r.Config.GlobalPackagesDir()
	binDir := r.Config.BinDir()

	for _, entry := range entries {
		pkgDir, err := safeGlobalPackageDir(packagesDir, entry.Name)
		if err != nil {
			unfixable = append(unfixable, fmt.Sprintf("%s: %v", entry.Name, err))
			continue
		}

		dirInfo, err := os.Stat(pkgDir)
		if err != nil || !dirInfo.IsDir() {
			unfixable = append(unfixable, fmt.Sprintf("%s: isolated directory missing (%s)", entry.Name, pkgDir))
			continue
		}

		for _, cmd := range entry.Bins {
			if err := validateGlobalBinName(cmd); err != nil {
				unfixable = append(unfixable, fmt.Sprintf("%s: %v", entry.Name, err))
				continue
			}
			if isReservedGlobalBinName(cmd) {
				unfixable = append(unfixable, fmt.Sprintf("%s: binary %q conflicts with reserved n1 command", entry.Name, cmd))
				continue
			}

			stagedTarget := globalStagedBinPath(pkgDir, cmd, isWindows)
			targetInfo, targetErr := os.Stat(stagedTarget)
			targetValid := targetErr == nil && !targetInfo.IsDir()
			if !targetValid {
				unfixable = append(unfixable, fmt.Sprintf("%s: staged binary missing (%s)", entry.Name, stagedTarget))
				continue
			}

			exposedPath := globalExposedBinPath(binDir, cmd, isWindows)
			issueKind := inspectGlobalExposedBin(exposedPath, stagedTarget, targetInfo, binDir, isWindows)
			switch issueKind {
			case globalBinOK:
				// healthy
			case globalBinFixable:
				fixable = append(fixable, fixableGlobalBin{
					pkgName: entry.Name,
					pkgDir:  pkgDir,
					cmd:     cmd,
				})
			case globalBinConflict:
				unfixable = append(unfixable, fmt.Sprintf("%s: exposed binary %s conflicts with unmanaged file", entry.Name, exposedPath))
			}
		}
	}

	return unfixable, fixable
}

type globalBinState int

const (
	globalBinOK globalBinState = iota
	globalBinFixable
	globalBinConflict
)

func inspectGlobalExposedBin(exposedPath, stagedTarget string, targetInfo os.FileInfo, binDir string, isWindows bool) globalBinState {
	linfo, lerr := os.Lstat(exposedPath)
	if lerr != nil {
		if errors.Is(lerr, os.ErrNotExist) {
			return globalBinFixable
		}
		return globalBinConflict
	}

	if isWindows {
		if linfo.IsDir() || !linfo.Mode().IsRegular() {
			return globalBinConflict
		}
		expectedContent, err := expectedWindowsWrapperContent(binDir, stagedTarget)
		if err != nil {
			return globalBinConflict
		}
		data, err := os.ReadFile(exposedPath)
		if err != nil {
			return globalBinConflict
		}
		content := string(data)
		if strings.EqualFold(strings.TrimSpace(content), strings.TrimSpace(expectedContent)) {
			return globalBinOK
		}
		// Only auto-repair wrappers that look like n1-generated global shims pointing into global/packages/.
		lowerSlash := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(content)), `\`, "/")
		if strings.HasPrefix(lowerSlash, "@echo off") &&
			strings.Contains(lowerSlash, `call "%~dp0/`) &&
			strings.Contains(lowerSlash, "global/packages/") {
			return globalBinFixable
		}
		return globalBinConflict
	}

	if linfo.Mode()&os.ModeSymlink == 0 {
		return globalBinConflict
	}

	sinfo, serr := os.Stat(exposedPath)
	if serr != nil {
		return globalBinFixable
	}
	if !sinfo.IsDir() && os.SameFile(sinfo, targetInfo) {
		return globalBinOK
	}

	// Symlink points to a different existing file or directory; only auto-relink
	// if it targets inside n1's global/packages/ tree to avoid clobbering unrelated symlinks.
	if linkTarget, err := os.Readlink(exposedPath); err == nil {
		if strings.Contains(filepath.ToSlash(linkTarget), "global/packages/") {
			return globalBinFixable
		}
	}
	return globalBinConflict
}

func relinkGlobalBin(binDir, pkgDir, cmd string, isWindows bool) error {
	cleanBinDir := filepath.Clean(binDir)
	if err := os.MkdirAll(cleanBinDir, 0o755); err != nil {
		return fmt.Errorf("create bin directory %s: %w", cleanBinDir, err)
	}

	stagedTarget := globalStagedBinPath(filepath.Clean(pkgDir), cmd, isWindows)
	info, err := os.Stat(stagedTarget)
	if err != nil {
		return fmt.Errorf("stat staged binary %s: %w", stagedTarget, err)
	}
	if info.IsDir() {
		return fmt.Errorf("staged binary %s is a directory", stagedTarget)
	}

	exposedPath := globalExposedBinPath(cleanBinDir, cmd, isWindows)
	if isWindows {
		content, err := expectedWindowsWrapperContent(cleanBinDir, stagedTarget)
		if err != nil {
			return err
		}
		tmp, err := os.CreateTemp(cleanBinDir, ".n1-doctor-bin-*.cmd")
		if err != nil {
			return err
		}
		tmpPath := tmp.Name()
		committed := false
		defer func() {
			if !committed {
				_ = os.Remove(tmpPath)
			}
		}()
		if _, err := tmp.WriteString(content); err != nil {
			_ = tmp.Close()
			return err
		}
		if err := tmp.Close(); err != nil {
			return err
		}
		if err := os.Chmod(tmpPath, 0o755); err != nil {
			return err
		}
		if err := os.Rename(tmpPath, exposedPath); err != nil {
			return err
		}
		committed = true
		return nil
	}

	mode := info.Mode().Perm()
	if mode&0o111 != 0o111 {
		if err := os.Chmod(stagedTarget, mode|0o111); err != nil {
			return fmt.Errorf("chmod staged binary %s: %w", stagedTarget, err)
		}
	}

	relTarget, err := filepath.Rel(cleanBinDir, stagedTarget)
	if err != nil {
		return fmt.Errorf("compute relative bin symlink for %q: %w", cmd, err)
	}

	tmpFile, err := os.CreateTemp(cleanBinDir, ".n1-doctor-bin-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Remove(tmpPath); err != nil {
		return err
	}

	if err := os.Symlink(relTarget, tmpPath); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, exposedPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func expectedWindowsWrapperContent(binDir, stagedTarget string) (string, error) {
	relTarget, err := filepath.Rel(filepath.Clean(binDir), filepath.Clean(stagedTarget))
	if err != nil {
		return "", fmt.Errorf("compute relative bin wrapper path: %w", err)
	}
	winRelTarget := strings.ReplaceAll(filepath.ToSlash(relTarget), "/", `\`)
	return fmt.Sprintf("@ECHO off\r\ncall \"%%~dp0\\%s\" %%*\r\n", winRelTarget), nil
}

func globalStagedBinPath(pkgDir, cmd string, isWindows bool) string {
	if isWindows {
		return filepath.Join(pkgDir, "node_modules", ".bin", cmd+".cmd")
	}
	return filepath.Join(pkgDir, "node_modules", ".bin", cmd)
}

func globalExposedBinPath(binDir, cmd string, isWindows bool) string {
	if isWindows {
		return filepath.Join(binDir, cmd+".cmd")
	}
	return filepath.Join(binDir, cmd)
}

func safeGlobalPackageDir(packagesDir, pkgName string) (string, error) {
	base := filepath.Clean(packagesDir)
	if base == "" || base == "." {
		return "", errors.New("global packages directory is empty")
	}
	encoded := config.EncodePackageName(pkgName)
	if encoded == "" || encoded == "." || encoded == ".." || strings.ContainsAny(encoded, "/\\\x00\r\n:") {
		return "", fmt.Errorf("invalid global package name %q", pkgName)
	}
	dir := filepath.Clean(filepath.Join(base, encoded))
	if filepath.Dir(dir) != base || filepath.Base(dir) != encoded {
		return "", fmt.Errorf("global package path for %q escapes %s", pkgName, base)
	}
	return dir, nil
}

func validateGlobalBinName(cmdName string) error {
	if cmdName == "" || cmdName == "." || cmdName == ".." || strings.TrimSpace(cmdName) != cmdName {
		return fmt.Errorf("invalid bin command name %q", cmdName)
	}
	for _, r := range cmdName {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid bin command name %q: contains control character", cmdName)
		}
	}
	if strings.ContainsAny(cmdName, `/\:`) || strings.Contains(cmdName, "..") || filepath.Base(cmdName) != cmdName {
		return fmt.Errorf("invalid bin command name %q", cmdName)
	}
	return nil
}

func isReservedGlobalBinName(cmdName string) bool {
	base := strings.ToLower(strings.TrimSpace(cmdName))
	for {
		if strings.HasSuffix(base, ".exe") {
			base = strings.TrimSuffix(base, ".exe")
		} else if strings.HasSuffix(base, ".cmd") {
			base = strings.TrimSuffix(base, ".cmd")
		} else {
			break
		}
	}
	return slices.Contains([]string{"n1", "n1x", "node", "npm", "npx"}, base)
}

func (r *Runner) checkTmp(fix bool) CheckResult {
	res := CheckResult{
		ID:   "tmp",
		Name: "Temporary directory",
	}

	cm := cachemgr.NewManager(r.Config)
	dryReport, err := cm.Clean([]cachemgr.Target{cachemgr.TargetTmp}, true)
	if err != nil {
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Failed to inspect temporary directory %s: %v", r.Config.TmpDir(), err)
		return res
	}
	if len(dryReport.Areas) == 0 || dryReport.Areas[0].Entries == 0 {
		res.Status = StatusOK
		res.Message = "No leftover temporary files"
		return res
	}

	area := dryReport.Areas[0]
	if fix {
		cleanReport, cleanErr := cm.Clean([]cachemgr.Target{cachemgr.TargetTmp}, false)
		if cleanErr != nil {
			res.Status = StatusFail
			res.Message = fmt.Sprintf("Failed to clean temporary directory %s: %v", area.Path, cleanErr)
			return res
		}
		verifyReport, verifyErr := cm.Clean([]cachemgr.Target{cachemgr.TargetTmp}, true)
		if verifyErr != nil {
			res.Status = StatusFail
			res.Message = fmt.Sprintf("Failed to verify temporary directory %s after cleanup: %v", area.Path, verifyErr)
			return res
		}
		if len(verifyReport.Areas) > 0 && verifyReport.Areas[0].Entries > 0 {
			rem := verifyReport.Areas[0]
			res.Status = StatusFail
			res.Message = fmt.Sprintf("Temporary directory %s still has %d leftover %s",
				rem.Path, rem.Entries, pluralize(rem.Entries, "entry", "entries"))
			return res
		}

		res.Status = StatusFixed
		res.Message = fmt.Sprintf("Removed %d leftover temporary %s (%s)",
			area.Entries, pluralize(area.Entries, "entry", "entries"), cachemgr.FormatBytes(cleanReport.FreedBytes))
		return res
	}

	res.Status = StatusWarn
	res.Message = fmt.Sprintf("Found %d leftover temporary %s (%s) in %s",
		area.Entries, pluralize(area.Entries, "entry", "entries"), cachemgr.FormatBytes(area.Bytes), area.Path)
	res.Hint = `Run "n1 doctor --fix" or "n1 cache clean tmp" to clean up`
	return res
}

func (r *Runner) checkProject(workDir string) CheckResult {
	res := CheckResult{
		ID:   "project",
		Name: "Project",
	}

	rootDir, err := project.FindRoot(workDir)
	if err != nil {
		if errors.Is(err, project.ErrNotFound) {
			res.Status = StatusOK
			res.Message = "No package.json found in current directory tree (skipped)"
			return res
		}
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Failed to locate project root: %v", err)
		return res
	}

	pkg, err := project.ReadPackageJSON(rootDir)
	if err != nil {
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Invalid package.json in %s: %v", rootDir, err)
		res.Hint = "Fix the JSON syntax error in package.json"
		return res
	}

	lf, err := lockfile.Read(rootDir)
	if err != nil {
		if errors.Is(err, lockfile.ErrNotFound) {
			res.Status = StatusWarn
			res.Message = fmt.Sprintf("n1.lock not found in %s", rootDir)
			res.Hint = `Run "n1 install" to generate n1.lock and install dependencies`
			return res
		}
		var verErr *lockfile.VersionError
		if errors.As(err, &verErr) && verErr != nil {
			res.Status = StatusWarn
			res.Message = fmt.Sprintf("n1.lock is version %d (current is %d)", verErr.Got, verErr.Want)
			res.Hint = fmt.Sprintf(`Run "n1 install" to migrate n1.lock to version %d`, verErr.Want)
			return res
		}
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Invalid n1.lock in %s: %v", rootDir, err)
		res.Hint = `Fix or remove n1.lock and run "n1 install"`
		return res
	}

	if !lf.MatchesManifest(pkg) {
		res.Status = StatusWarn
		res.Message = fmt.Sprintf("n1.lock is out of sync with package.json in %s", rootDir)
		res.Hint = `Run "n1 install" to synchronize n1.lock and node_modules`
		return res
	}

	nmPath := filepath.Join(rootDir, "node_modules")
	nmInfo, nmErr := os.Stat(nmPath)
	if nmErr != nil {
		if errors.Is(nmErr, os.ErrNotExist) {
			res.Status = StatusWarn
			res.Message = fmt.Sprintf("node_modules not found in %s", rootDir)
			res.Hint = `Run "n1 install" to install dependencies`
			return res
		}
		res.Status = StatusFail
		res.Message = fmt.Sprintf("Cannot stat %s: %v", nmPath, nmErr)
		return res
	}
	if !nmInfo.IsDir() {
		res.Status = StatusFail
		res.Message = fmt.Sprintf("%s exists and is not a directory", nmPath)
		res.Hint = `Remove the conflicting node_modules file and run "n1 install"`
		return res
	}

	res.Status = StatusOK
	res.Message = fmt.Sprintf("Project manifest, n1.lock (v%d), and node_modules are healthy (%s)", lockfile.CurrentVersion, rootDir)
	return res
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
