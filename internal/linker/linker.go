package linker

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// PackageNode describes a resolved package and its unpacked location in the store.
type PackageNode struct {
	Name         string
	Version      string
	StoreDir     string            // source dir in ~/.n1/cache/store/<encoded>@<ver>
	Bin          map[string]string // command -> relative path inside package
	Dependencies map[string]string // dep name -> exact resolved version
}

// Graph is a layout-agnostic logical dependency graph for a project.
type Graph struct {
	RootDeps map[string]string      // root direct dep name -> exact resolved version
	Packages map[string]PackageNode // key: name + "@" + version
}

// Linker materializes a logical dependency graph into a project's node_modules directory.
type Linker interface {
	Link(projectDir string, graph Graph) error
}

// Placement maps a resolved package node to its relative path inside node_modules.
type Placement struct {
	RelPath string // relative path inside projectDir/node_modules (e.g. "lodash", "@types/node", "a/node_modules/b")
	Node    PackageNode
}

// PackageKey returns the canonical Graph.Packages key for name and version.
func PackageKey(name, version string) string {
	return name + "@" + version
}

// HoistedLinker implements Linker using an npm-compatible hoisted node_modules layout.
type HoistedLinker struct{}

var _ Linker = (*HoistedLinker)(nil)

// NewHoistedLinker constructs a HoistedLinker.
func NewHoistedLinker() *HoistedLinker {
	return &HoistedLinker{}
}

// ComputeHoistLayout computes a deterministic hoisted node_modules placement plan for graph.
func ComputeHoistLayout(graph Graph) ([]Placement, error) {
	if len(graph.RootDeps) == 0 {
		return nil, nil
	}

	reachable, err := collectReachable(graph)
	if err != nil {
		return nil, err
	}

	// Step A: choose the top-level hoisted version for each reachable package name.
	topLevel := make(map[string]string)
	for _, name := range sortedMapKeys(graph.RootDeps) {
		topLevel[name] = graph.RootDeps[name]
	}

	// Count how many distinct reachable package nodes depend on each transitive (name, version).
	refCounts := make(map[string]map[string]int)
	for _, pkgKey := range sortedNodeKeys(reachable) {
		node := reachable[pkgKey]
		for _, depName := range sortedMapKeys(node.Dependencies) {
			if _, isRoot := graph.RootDeps[depName]; isRoot {
				continue
			}
			depVer := node.Dependencies[depName]
			if refCounts[depName] == nil {
				refCounts[depName] = make(map[string]int)
			}
			refCounts[depName][depVer]++
		}
	}

	for _, depName := range sortedNestedMapKeys(refCounts) {
		counts := refCounts[depName]
		bestVer := ""
		bestCount := -1
		for _, ver := range sortedIntMapKeys(counts) {
			c := counts[ver]
			if c > bestCount || (c == bestCount && compareVersions(ver, bestVer) > 0) {
				bestVer = ver
				bestCount = c
			}
		}
		topLevel[depName] = bestVer
	}

	// Step B: place top-level packages and nest conflict copies via BFS.
	type queueItem struct {
		relPath   string
		node      PackageNode
		ancestors map[string]bool
	}

	placed := make(map[string]PackageNode, len(topLevel))
	queue := make([]queueItem, 0, len(topLevel))

	for _, name := range sortedMapKeys(topLevel) {
		ver := topLevel[name]
		key := PackageKey(name, ver)
		node := reachable[key]
		placed[name] = node
		queue = append(queue, queueItem{
			relPath:   name,
			node:      node,
			ancestors: map[string]bool{key: true},
		})
	}

	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		for _, depName := range sortedMapKeys(cur.node.Dependencies) {
			depVer := cur.node.Dependencies[depName]
			if visible, ok := resolveVisible(placed, cur.relPath, depName); ok && visible.Version == depVer {
				continue
			}

			depKey := PackageKey(depName, depVer)
			if cur.ancestors[depKey] {
				// Circular dependency detected along this placement path; stop nesting.
				continue
			}

			childRelPath := cur.relPath + "/node_modules/" + depName
			depNode := reachable[depKey]
			placed[childRelPath] = depNode

			nextAncestors := make(map[string]bool, len(cur.ancestors)+1)
			for k := range cur.ancestors {
				nextAncestors[k] = true
			}
			nextAncestors[depKey] = true

			queue = append(queue, queueItem{
				relPath:   childRelPath,
				node:      depNode,
				ancestors: nextAncestors,
			})
		}
	}

	placements := make([]Placement, 0, len(placed))
	for relPath, node := range placed {
		placements = append(placements, Placement{
			RelPath: relPath,
			Node:    node,
		})
	}

	slices.SortFunc(placements, func(a, b Placement) int {
		if len(a.RelPath) != len(b.RelPath) {
			if len(a.RelPath) < len(b.RelPath) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.RelPath, b.RelPath)
	})

	return placements, nil
}

// Link materializes the dependency graph into <projectDir>/node_modules.
func (l *HoistedLinker) Link(projectDir string, graph Graph) error {
	if strings.TrimSpace(projectDir) == "" {
		return errors.New("project directory must not be empty")
	}

	absProjectDir, err := filepath.Abs(projectDir)
	if err != nil {
		return fmt.Errorf("resolve project directory %q: %w", projectDir, err)
	}

	placements, err := ComputeHoistLayout(graph)
	if err != nil {
		return err
	}

	// Validate source store directories and bin declarations before modifying node_modules.
	for _, p := range placements {
		if err := validatePackageName(p.Node.Name); err != nil {
			return err
		}
		if strings.TrimSpace(p.Node.StoreDir) == "" {
			return fmt.Errorf("store directory is empty for %s", PackageKey(p.Node.Name, p.Node.Version))
		}
		info, err := os.Stat(p.Node.StoreDir)
		if err != nil {
			return fmt.Errorf("stat store directory %s for %s: %w", p.Node.StoreDir, PackageKey(p.Node.Name, p.Node.Version), err)
		}
		if !info.IsDir() {
			return fmt.Errorf("store path %s for %s is not a directory", p.Node.StoreDir, PackageKey(p.Node.Name, p.Node.Version))
		}
		if !isNestedPlacement(p.RelPath) {
			for _, cmdName := range sortedMapKeys(p.Node.Bin) {
				if err := validateBinCommand(cmdName); err != nil {
					return fmt.Errorf("package %s: %w", PackageKey(p.Node.Name, p.Node.Version), err)
				}
				relBin := p.Node.Bin[cmdName]
				if err := validateRelativeBinPath(relBin); err != nil {
					return fmt.Errorf("package %s bin %q: %w", PackageKey(p.Node.Name, p.Node.Version), cmdName, err)
				}
				normalizedRel := filepath.FromSlash(strings.ReplaceAll(relBin, "\\", "/"))
				if !isWithinDir(p.Node.StoreDir, filepath.Join(p.Node.StoreDir, normalizedRel)) {
					return fmt.Errorf("package %s bin %q target %q escapes package directory", PackageKey(p.Node.Name, p.Node.Version), cmdName, relBin)
				}
			}
		}
	}

	nodeModulesDir := filepath.Join(absProjectDir, "node_modules")
	if err := os.RemoveAll(nodeModulesDir); err != nil {
		return fmt.Errorf("remove existing node_modules %s: %w", nodeModulesDir, err)
	}

	if len(placements) == 0 {
		return nil
	}

	if err := os.MkdirAll(nodeModulesDir, 0o755); err != nil {
		return fmt.Errorf("create node_modules directory %s: %w", nodeModulesDir, err)
	}

	for _, p := range placements {
		destDir := filepath.Join(nodeModulesDir, filepath.FromSlash(p.RelPath))
		if !isWithinDir(nodeModulesDir, destDir) {
			return fmt.Errorf("placement path %q escapes node_modules", p.RelPath)
		}
		if err := materializePackage(p.Node.StoreDir, destDir); err != nil {
			return fmt.Errorf("materialize %s into %s: %w", PackageKey(p.Node.Name, p.Node.Version), p.RelPath, err)
		}
	}

	if err := generateBinEntries(nodeModulesDir, placements, graph.RootDeps); err != nil {
		return err
	}

	return nil
}

func collectReachable(graph Graph) (map[string]PackageNode, error) {
	reachable := make(map[string]PackageNode)
	queue := make([]string, 0, len(graph.RootDeps))

	for _, name := range sortedMapKeys(graph.RootDeps) {
		ver := graph.RootDeps[name]
		if err := validatePackageName(name); err != nil {
			return nil, fmt.Errorf("root dependency: %w", err)
		}
		if ver == "" {
			return nil, fmt.Errorf("root dependency %q has empty version", name)
		}
		key := PackageKey(name, ver)
		node, ok := graph.Packages[key]
		if !ok {
			return nil, fmt.Errorf("missing root dependency %s in graph", key)
		}
		normalized, err := normalizeNode(name, ver, node)
		if err != nil {
			return nil, err
		}
		if _, seen := reachable[key]; !seen {
			reachable[key] = normalized
			queue = append(queue, key)
		}
	}

	for head := 0; head < len(queue); head++ {
		parentKey := queue[head]
		parent := reachable[parentKey]

		for _, depName := range sortedMapKeys(parent.Dependencies) {
			depVer := parent.Dependencies[depName]
			if err := validatePackageName(depName); err != nil {
				return nil, fmt.Errorf("dependency of %s: %w", parentKey, err)
			}
			if depVer == "" {
				return nil, fmt.Errorf("dependency %q of %s has empty version", depName, parentKey)
			}
			depKey := PackageKey(depName, depVer)
			depNode, ok := graph.Packages[depKey]
			if !ok {
				return nil, fmt.Errorf("missing dependency %s required by %s", depKey, parentKey)
			}
			normalized, err := normalizeNode(depName, depVer, depNode)
			if err != nil {
				return nil, err
			}
			if _, seen := reachable[depKey]; !seen {
				reachable[depKey] = normalized
				queue = append(queue, depKey)
			}
		}
	}

	return reachable, nil
}

func normalizeNode(expectedName, expectedVersion string, node PackageNode) (PackageNode, error) {
	if node.Name == "" {
		node.Name = expectedName
	} else if node.Name != expectedName {
		return PackageNode{}, fmt.Errorf("package node name mismatch for %s: got %q", PackageKey(expectedName, expectedVersion), node.Name)
	}
	if node.Version == "" {
		node.Version = expectedVersion
	} else if node.Version != expectedVersion {
		return PackageNode{}, fmt.Errorf("package node version mismatch for %s: got %q", PackageKey(expectedName, expectedVersion), node.Version)
	}
	return node, nil
}

// resolveVisible walks ancestor node_modules scopes from parentRelPath up to root node_modules
// to find the nearest visible placement for depName.
func resolveVisible(placed map[string]PackageNode, parentRelPath, depName string) (PackageNode, bool) {
	scope := parentRelPath
	for {
		candidate := scope + "/node_modules/" + depName
		if node, ok := placed[candidate]; ok {
			return node, true
		}
		idx := strings.LastIndex(scope, "/node_modules/")
		if idx == -1 {
			break
		}
		scope = scope[:idx]
	}

	node, ok := placed[depName]
	return node, ok
}

const maxSymlinkHops = 40

func materializePackage(storeDir, destDir string) (retErr error) {
	if err := os.RemoveAll(destDir); err != nil {
		return fmt.Errorf("clear destination %s: %w", destDir, err)
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return fmt.Errorf("create destination %s: %w", destDir, err)
	}
	defer func() {
		if retErr != nil {
			_ = os.RemoveAll(destDir)
		}
	}()

	var createdSymlinks []string
	if err := copyTree(storeDir, destDir, destDir, &createdSymlinks); err != nil {
		return err
	}

	if len(createdSymlinks) > 0 {
		realDestDir, err := filepath.EvalSymlinks(destDir)
		if err != nil {
			return fmt.Errorf("resolve destination dir %s: %w", destDir, err)
		}
		for _, symPath := range createdSymlinks {
			if err := verifySymlinkChain(realDestDir, destDir, symPath); err != nil {
				return err
			}
		}
	}

	return nil
}

// verifySymlinkChain validates a created symlink by walking its target segment-by-segment
// anchored at realDestDir, following any intermediate symlinks up to maxSymlinkHops without
// requiring leaf paths to exist on disk. Any step escaping realDestDir, any absolute target,
// or any symlink loop is rejected.
func verifySymlinkChain(realDestDir, destDir, symPath string) error {
	relSym, err := filepath.Rel(destDir, symPath)
	if err != nil {
		return fmt.Errorf("compute relative symlink path for %s: %w", symPath, err)
	}
	realSymPath := filepath.Join(realDestDir, relSym)
	if !isWithinDir(realDestDir, realSymPath) {
		return fmt.Errorf("symlink %s is outside package directory", symPath)
	}

	initialTarget, err := os.Readlink(realSymPath)
	if err != nil {
		return fmt.Errorf("read symlink %s: %w", symPath, err)
	}
	if err := validateRawSymlinkTarget(symPath, initialTarget); err != nil {
		return err
	}

	curDir := filepath.Dir(realSymPath)
	remaining := splitPathSegments(initialTarget)
	hops := 1

	for len(remaining) > 0 {
		seg := remaining[0]
		remaining = remaining[1:]

		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			parent := filepath.Dir(curDir)
			if !isWithinDirOrEqual(realDestDir, parent) {
				return fmt.Errorf("symlink %s escapes package directory", symPath)
			}
			curDir = parent
			continue
		}

		next := filepath.Join(curDir, seg)
		if !isWithinDirOrEqual(realDestDir, next) {
			return fmt.Errorf("symlink %s escapes package directory", symPath)
		}

		info, err := os.Lstat(next)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// Non-existent component: advance lexically so subsequent ".." segments
				// are still checked against realDestDir.
				curDir = next
				continue
			}
			return fmt.Errorf("lstat %s while verifying symlink %s: %w", next, symPath, err)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > maxSymlinkHops {
				return fmt.Errorf("symlink %s exceeds maximum hop limit (%d): possible symlink loop", symPath, maxSymlinkHops)
			}
			nextTarget, err := os.Readlink(next)
			if err != nil {
				return fmt.Errorf("read intermediate symlink %s for %s: %w", next, symPath, err)
			}
			if err := validateRawSymlinkTarget(symPath, nextTarget); err != nil {
				return err
			}
			nextSegs := splitPathSegments(nextTarget)
			remaining = append(nextSegs, remaining...)
			// Keep curDir as the directory containing the intermediate symlink.
			continue
		}

		curDir = next
	}

	if !isWithinDirOrEqual(realDestDir, curDir) {
		return fmt.Errorf("symlink %s escapes package directory", symPath)
	}
	return nil
}

func splitPathSegments(p string) []string {
	return strings.Split(strings.ReplaceAll(p, "\\", "/"), "/")
}

func validateRawSymlinkTarget(symPath, target string) error {
	if target == "" {
		return fmt.Errorf("symlink %s has empty target", symPath)
	}
	if strings.ContainsAny(target, "\x00") {
		return fmt.Errorf("symlink %s has invalid target %q", symPath, target)
	}
	if filepath.IsAbs(target) || strings.HasPrefix(target, "/") || strings.HasPrefix(target, "\\") || hasWindowsDrivePrefix(target) {
		return fmt.Errorf("symlink %s has absolute target %q", symPath, target)
	}
	return nil
}

func copyTree(srcDir, dstDir, pkgDestDir string, createdSymlinks *[]string) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return fmt.Errorf("read directory %s: %w", srcDir, err)
	}

	for _, entry := range entries {
		srcPath := filepath.Join(srcDir, entry.Name())
		dstPath := filepath.Join(dstDir, entry.Name())

		info, err := os.Lstat(srcPath)
		if err != nil {
			return fmt.Errorf("lstat %s: %w", srcPath, err)
		}

		mode := info.Mode()
		switch {
		case mode.IsDir():
			if err := os.MkdirAll(dstPath, 0o755); err != nil {
				return fmt.Errorf("create directory %s: %w", dstPath, err)
			}
			if err := copyTree(srcPath, dstPath, pkgDestDir, createdSymlinks); err != nil {
				return err
			}
		case mode.IsRegular():
			if err := linkOrCopyFile(srcPath, dstPath, mode.Perm()); err != nil {
				return err
			}
		case mode&os.ModeSymlink != 0:
			linkTarget, err := os.Readlink(srcPath)
			if err != nil {
				return fmt.Errorf("read symlink %s: %w", srcPath, err)
			}
			if err := validateSymlinkTarget(pkgDestDir, dstPath, linkTarget); err != nil {
				return err
			}
			if err := os.Symlink(linkTarget, dstPath); err != nil {
				return fmt.Errorf("create symlink %s -> %s: %w", dstPath, linkTarget, err)
			}
			*createdSymlinks = append(*createdSymlinks, dstPath)
		default:
			return fmt.Errorf("unsupported file type %s at %s", mode.Type(), srcPath)
		}
	}

	return nil
}

func linkOrCopyFile(src, dst string, perm os.FileMode) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	return copyFile(src, dst, perm)
}

func copyFile(src, dst string, perm os.FileMode) (retErr error) {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open source file %s: %w", src, err)
	}
	defer func() { _ = in.Close() }()

	if perm == 0 {
		perm = 0o644
	}

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm|0o200)
	if err != nil {
		return fmt.Errorf("create destination file %s: %w", dst, err)
	}
	defer func() {
		if retErr != nil {
			_ = out.Close()
			_ = os.Remove(dst)
		}
	}()

	if _, err := io.Copy(out, in); err != nil {
		return fmt.Errorf("copy %s to %s: %w", src, dst, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("close destination file %s: %w", dst, err)
	}
	if err := os.Chmod(dst, perm); err != nil {
		return fmt.Errorf("chmod destination file %s: %w", dst, err)
	}
	return nil
}

func generateBinEntries(nodeModulesDir string, placements []Placement, rootDeps map[string]string) error {
	var transitiveTop []Placement
	var rootTop []Placement

	for _, p := range placements {
		if isNestedPlacement(p.RelPath) || len(p.Node.Bin) == 0 {
			continue
		}
		if rootVer, isRoot := rootDeps[p.Node.Name]; isRoot && rootVer == p.Node.Version {
			rootTop = append(rootTop, p)
		} else {
			transitiveTop = append(transitiveTop, p)
		}
	}

	if len(transitiveTop) == 0 && len(rootTop) == 0 {
		return nil
	}

	slices.SortFunc(transitiveTop, func(a, b Placement) int {
		return strings.Compare(a.RelPath, b.RelPath)
	})
	slices.SortFunc(rootTop, func(a, b Placement) int {
		return strings.Compare(a.RelPath, b.RelPath)
	})

	binDir := filepath.Join(nodeModulesDir, ".bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return fmt.Errorf("create .bin directory %s: %w", binDir, err)
	}

	// Process transitive top-level packages first so root direct dependencies always win collisions.
	ordered := slices.Concat(transitiveTop, rootTop)
	for _, p := range ordered {
		pkgDestDir := filepath.Join(nodeModulesDir, filepath.FromSlash(p.RelPath))
		realPkgDestDir, err := filepath.EvalSymlinks(pkgDestDir)
		if err != nil {
			return fmt.Errorf("resolve package directory %s: %w", pkgDestDir, err)
		}

		for _, cmdName := range sortedMapKeys(p.Node.Bin) {
			if err := validateBinCommand(cmdName); err != nil {
				return fmt.Errorf("package %s: %w", PackageKey(p.Node.Name, p.Node.Version), err)
			}
			relBin := p.Node.Bin[cmdName]
			if err := validateRelativeBinPath(relBin); err != nil {
				return fmt.Errorf("package %s bin %q: %w", PackageKey(p.Node.Name, p.Node.Version), cmdName, err)
			}

			normalizedRel := filepath.FromSlash(strings.ReplaceAll(relBin, "\\", "/"))
			targetPath := filepath.Join(pkgDestDir, normalizedRel)
			if !isWithinDir(pkgDestDir, targetPath) {
				return fmt.Errorf("package %s bin %q target %q escapes package directory", PackageKey(p.Node.Name, p.Node.Version), cmdName, relBin)
			}

			realTargetPath, err := filepath.EvalSymlinks(targetPath)
			if err != nil {
				return fmt.Errorf("package %s bin %q target %q: %w", PackageKey(p.Node.Name, p.Node.Version), cmdName, relBin, err)
			}
			if !isWithinDir(realPkgDestDir, realTargetPath) {
				return fmt.Errorf("package %s bin %q target %q escapes package directory via symlink", PackageKey(p.Node.Name, p.Node.Version), cmdName, relBin)
			}

			if err := createBinEntry(binDir, cmdName, targetPath); err != nil {
				return fmt.Errorf("package %s bin %q: %w", PackageKey(p.Node.Name, p.Node.Version), cmdName, err)
			}
		}
	}

	return nil
}

func isNestedPlacement(relPath string) bool {
	return strings.Contains(relPath, "/node_modules/")
}

func validatePackageName(name string) error {
	if name == "" {
		return errors.New("package name must not be empty")
	}
	if strings.ContainsAny(name, "\\\x00\r\n") {
		return fmt.Errorf("invalid package name %q: contains forbidden characters", name)
	}
	if filepath.IsAbs(name) || strings.HasPrefix(name, "/") || hasWindowsDrivePrefix(name) {
		return fmt.Errorf("invalid package name %q: absolute path not allowed", name)
	}

	if strings.HasPrefix(name, "@") {
		parts := strings.Split(name, "/")
		if len(parts) != 2 {
			return fmt.Errorf("invalid scoped package name %q", name)
		}
		scope, pkg := parts[0], parts[1]
		if len(scope) < 2 || scope == "@." || scope == "@.." || strings.Contains(scope, ":") {
			return fmt.Errorf("invalid package scope in %q", name)
		}
		return validatePackageSegment(pkg, name)
	}

	if strings.Contains(name, "/") {
		return fmt.Errorf("invalid unscoped package name %q: must not contain '/'", name)
	}
	if name == ".bin" {
		return fmt.Errorf("invalid package name %q: reserved name", name)
	}
	return validatePackageSegment(name, name)
}

func validatePackageSegment(seg, fullName string) error {
	if seg == "" || seg == "." || seg == ".." || seg == "node_modules" {
		return fmt.Errorf("invalid package name %q", fullName)
	}
	if strings.Contains(seg, ":") {
		return fmt.Errorf("invalid package name %q: contains ':'", fullName)
	}
	return nil
}

func validateBinCommand(cmdName string) error {
	if cmdName == "" || cmdName == "." || cmdName == ".." {
		return fmt.Errorf("invalid bin command name %q", cmdName)
	}
	if strings.ContainsAny(cmdName, "/\\\x00\r\n:") || strings.Contains(cmdName, "..") {
		return fmt.Errorf("invalid bin command name %q", cmdName)
	}
	if filepath.Base(cmdName) != cmdName {
		return fmt.Errorf("invalid bin command name %q", cmdName)
	}
	return nil
}

func validateRelativeBinPath(relBin string) error {
	if strings.TrimSpace(relBin) == "" {
		return errors.New("bin target path must not be empty")
	}
	if strings.ContainsAny(relBin, "\x00\r\n") {
		return fmt.Errorf("invalid bin target path %q: contains forbidden characters", relBin)
	}
	if filepath.IsAbs(relBin) || strings.HasPrefix(relBin, "/") || strings.HasPrefix(relBin, "\\") || hasWindowsDrivePrefix(relBin) {
		return fmt.Errorf("invalid bin target path %q: absolute path not allowed", relBin)
	}
	return nil
}

func validateSymlinkTarget(pkgDestDir, dstPath, linkTarget string) error {
	if err := validateRawSymlinkTarget(dstPath, linkTarget); err != nil {
		return err
	}

	normalized := filepath.FromSlash(strings.ReplaceAll(linkTarget, "\\", "/"))
	resolved := filepath.Clean(filepath.Join(filepath.Dir(dstPath), normalized))
	if !isWithinDirOrEqual(pkgDestDir, resolved) {
		return fmt.Errorf("symlink %s target %q escapes package directory", dstPath, linkTarget)
	}
	return nil
}

func hasWindowsDrivePrefix(p string) bool {
	if len(p) < 2 || p[1] != ':' {
		return false
	}
	c := p[0]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// isWithinDir reports whether target is strictly inside base.
func isWithinDir(base, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(target))
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// isWithinDirOrEqual reports whether target is inside or equal to base.
func isWithinDirOrEqual(base, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(target))
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

type parsedSemVer struct {
	valid     bool
	major     int
	minor     int
	patch     int
	isRelease bool
	pre       string
}

func parseSemVer(v string) parsedSemVer {
	s := strings.TrimPrefix(v, "v")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var pre string
	isRelease := true
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
		isRelease = false
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return parsedSemVer{}
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	patch, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || major < 0 || minor < 0 || patch < 0 {
		return parsedSemVer{}
	}
	return parsedSemVer{
		valid:     true,
		major:     major,
		minor:     minor,
		patch:     patch,
		isRelease: isRelease,
		pre:       pre,
	}
}

// compareVersions defines a deterministic strict total order favoring higher SemVer versions,
// falling back to lexicographical ordering.
func compareVersions(a, b string) int {
	pa, pb := parseSemVer(a), parseSemVer(b)
	if pa.valid != pb.valid {
		if pa.valid {
			return 1
		}
		return -1
	}
	if pa.valid {
		if pa.major != pb.major {
			return compareInt(pa.major, pb.major)
		}
		if pa.minor != pb.minor {
			return compareInt(pa.minor, pb.minor)
		}
		if pa.patch != pb.patch {
			return compareInt(pa.patch, pb.patch)
		}
		if pa.isRelease != pb.isRelease {
			if pa.isRelease {
				return 1
			}
			return -1
		}
		if pa.pre != pb.pre {
			return strings.Compare(pa.pre, pb.pre)
		}
	}
	return strings.Compare(a, b)
}

func compareInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func sortedMapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func sortedNodeKeys(m map[string]PackageNode) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func sortedNestedMapKeys(m map[string]map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func sortedIntMapKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
