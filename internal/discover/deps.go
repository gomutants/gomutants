package discover

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// PackageDeps holds the transitive local forward-dependency closures and
// production //go:embed inputs resolved by ResolveDeps, all keyed by
// absolute package directory.
type PackageDeps struct {
	// ProdDeps maps a package directory to the sorted, deduplicated
	// directories of its transitive local production dependencies
	// (excluding the package itself).
	ProdDeps map[string][]string
	// TestDeps maps a package directory to the sorted, deduplicated
	// directories of the transitive local dependencies imported by its
	// production code, in-package tests, and external (_test) tests
	// (excluding the package itself).
	TestDeps map[string][]string
	// EmbedFiles maps each local package directory in the closure (including
	// dependency packages) to its production //go:embed files (dir-relative
	// slash paths).
	EmbedFiles map[string][]string
}

// ResolveDeps runs `go list -deps -test -json` using the Go toolchain at
// goroot to resolve the transitive local production and test dependencies
// (plus production //go:embed inputs) of patterns. tags, when non-empty, is
// forwarded as `-tags=<value>`.
//
// Standard-library packages and immutable versioned modules in the module
// cache are excluded: stdlib is pinned by the Go toolchain version and
// versioned modules are pinned by go.mod/go.sum. Main-module packages and
// local filesystem `replace` targets are included.
func ResolveDeps(ctx context.Context, dir, goroot string, patterns []string, tags string) (*PackageDeps, error) {
	entries, err := runGoList(ctx, filepath.Join(goroot, "bin", "go"), dir, "go list deps", []string{"-deps", "-test"}, patterns, tags)
	if err != nil {
		return nil, err
	}
	return buildPackageDeps(entries), nil
}

func buildPackageDeps(entries []goListPkg) *PackageDeps {
	dirByImport, embedFiles := indexLocalPackages(entries)

	prodDeps := make(map[string][]string)
	testDepSets := make(map[string]map[string]struct{})
	for _, p := range entries {
		recordPkgDeps(p, dirByImport, prodDeps, testDepSets)
	}

	testDeps := make(map[string][]string, len(testDepSets))
	for ownerDir, set := range testDepSets {
		testDeps[ownerDir] = slices.Sorted(maps.Keys(set))
	}

	return &PackageDeps{
		ProdDeps:   prodDeps,
		TestDeps:   testDeps,
		EmbedFiles: embedFiles,
	}
}

func indexLocalPackages(entries []goListPkg) (map[string]string, map[string][]string) {
	dirByImport := make(map[string]string)
	embedFiles := make(map[string][]string)
	for _, p := range entries {
		// Synthetic test-main binaries (ImportPath "<pkg>.test", ForTest "")
		// carry the test binary's combined Deps under the package's Dir;
		// skip them so test imports never leak into ProdDeps.
		if p.ForTest != "" || strings.HasSuffix(p.ImportPath, ".test") || !isLocalPkg(p) {
			continue
		}
		dirByImport[p.ImportPath] = p.Dir
		if len(p.EmbedFiles) > 0 {
			embedFiles[p.Dir] = p.EmbedFiles
		}
	}
	return dirByImport, embedFiles
}

func recordPkgDeps(p goListPkg, dirByImport map[string]string, prodDeps map[string][]string, testDepSets map[string]map[string]struct{}) {
	if p.ForTest != "" {
		ownerDir, ok := dirByImport[p.ForTest]
		if !ok {
			return
		}
		if deps := localDepDirs(ownerDir, p.Deps, dirByImport); len(deps) > 0 {
			addDirSet(testDepSets, ownerDir, deps)
		}
		return
	}
	if _, ok := dirByImport[p.ImportPath]; !ok {
		return
	}
	if deps := localDepDirs(p.Dir, p.Deps, dirByImport); len(deps) > 0 {
		prodDeps[p.Dir] = deps
		addDirSet(testDepSets, p.Dir, deps)
	}
}

// isLocalPkg reports whether p is a mutable local package whose files on
// disk can change without editing go.mod/go.sum: either part of a main
// module or targeted by a filesystem `replace` directive (empty Version).
func isLocalPkg(p goListPkg) bool {
	if p.Standard || p.Dir == "" || p.Module == nil {
		return false
	}
	return p.Module.Main || (p.Module.Replace != nil && p.Module.Replace.Version == "")
}

// localDepDirs maps each import path in deps to its local package directory
// via dirByImport, excluding ownerDir itself, and returns the sorted unique
// directories. Test-variant suffixes like `"mod/a [mod/a.test]"` are stripped
// so cycles through external test packages resolve back to the real package.
func localDepDirs(ownerDir string, deps []string, dirByImport map[string]string) []string {
	seen := make(map[string]struct{})
	for _, dep := range deps {
		imp, _, _ := strings.Cut(dep, " ")
		depDir, ok := dirByImport[imp]
		if !ok || depDir == ownerDir {
			continue
		}
		seen[depDir] = struct{}{}
	}
	return slices.Sorted(maps.Keys(seen))
}

func addDirSet(sets map[string]map[string]struct{}, owner string, dirs []string) {
	s := sets[owner]
	if s == nil {
		s = make(map[string]struct{}, len(dirs))
		sets[owner] = s
	}
	for _, d := range dirs {
		s[d] = struct{}{}
	}
}

// resolvePackagesFn indirects ResolvePackages so IntegrationClosure can be
// unit-tested against canned package sets without shelling out to `go list`.
var resolvePackagesFn = ResolvePackages

// IntegrationClosure computes the reverse-dependency closure of the target
// packages: R = targets ∪ {module-local packages whose imports or test
// imports transitively reach a target}. Only R's tests can possibly kill a
// mutant in a target package, so only R needs its test binaries built and its
// tests run for the cross-package per-test coverage map.
//
// It returns the R import paths (usable directly as `go test` arguments),
// their directories, and the -coverpkg value (the comma-joined target import
// paths) so that tests in importing packages record coverage on the mutated
// target code.
func IntegrationClosure(ctx context.Context, dir string, targetImportPaths []string, moduleName, tags string) (rPatterns, rDirs []string, coverPkg string, err error) {
	pkgs, err := resolvePackagesFn(ctx, dir, []string{moduleName + "/..."}, tags)
	if err != nil {
		return nil, nil, "", err
	}

	fwd, dirs := buildImportGraph(pkgs, moduleName)
	r := reverseClosure(targetImportPaths, fwd)
	return r, dirsFor(r, dirs), strings.Join(targetImportPaths, ","), nil
}

// buildImportGraph indexes the listed packages into a module-local forward
// import graph (package → the in-module packages its production OR test code
// imports) and an import-path → directory lookup.
func buildImportGraph(pkgs []Package, moduleName string) (fwd map[string][]string, dirs map[string]string) {
	fwd = make(map[string][]string, len(pkgs))
	dirs = make(map[string]string, len(pkgs))
	for _, p := range pkgs {
		dirs[p.ImportPath] = p.Dir
		fwd[p.ImportPath] = moduleLocalImports(p, moduleName)
	}
	return fwd, dirs
}

// dirsFor maps import paths to their directories in order, skipping any not
// present in the lookup (a target outside the listed module set has no dir).
func dirsFor(importPaths []string, dirs map[string]string) []string {
	out := make([]string, 0, len(importPaths))
	for _, ip := range importPaths {
		if d, ok := dirs[ip]; ok {
			out = append(out, d)
		}
	}
	return out
}

// moduleLocalImports returns the union of a package's regular, in-test, and
// external-test imports, keeping only those within moduleName. Deduplicated
// so a package imported from both production and test code appears once.
func moduleLocalImports(p Package, moduleName string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, group := range [][]string{p.Imports, p.TestImports, p.XTestImports} {
		for _, imp := range group {
			if !inModule(imp, moduleName) || seen[imp] {
				continue
			}
			seen[imp] = true
			out = append(out, imp)
		}
	}
	return out
}

// inModule reports whether import path imp belongs to module moduleName —
// either the module root package itself or a subpackage. The "/" guard stops
// a sibling module sharing a name prefix from being treated as local.
func inModule(imp, moduleName string) bool {
	return imp == moduleName || strings.HasPrefix(imp, moduleName+"/")
}

// reverseClosure returns the set of packages that can reach any target by
// following forward import edges — i.e. the targets plus every (transitive)
// importer of a target — as a sorted, deduplicated slice.
func reverseClosure(targets []string, fwd map[string][]string) []string {
	rev := make(map[string][]string)
	for pkg, deps := range fwd {
		for _, dep := range deps {
			rev[dep] = append(rev[dep], pkg)
		}
	}

	visited := make(map[string]bool, len(targets))
	var queue []string
	for _, t := range targets {
		if !visited[t] {
			visited[t] = true
			queue = append(queue, t)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, importer := range rev[cur] {
			if !visited[importer] {
				visited[importer] = true
				queue = append(queue, importer)
			}
		}
	}

	return slices.Sorted(maps.Keys(visited))
}
