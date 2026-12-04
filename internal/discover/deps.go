package discover

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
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

type goListModuleJSON struct {
	Main    bool `json:"Main"`
	Replace *struct {
		Version string `json:"Version"`
	} `json:"Replace"`
}

type goListDepJSON struct {
	Dir        string            `json:"Dir"`
	ImportPath string            `json:"ImportPath"`
	ForTest    string            `json:"ForTest"`
	Standard   bool              `json:"Standard"`
	Module     *goListModuleJSON `json:"Module"`
	Deps       []string          `json:"Deps"`
	EmbedFiles []string          `json:"EmbedFiles"`
	Error      *struct {
		Err string `json:"Err"`
	} `json:"Error"`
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
	args := []string{"list", "-deps", "-test", "-json"}
	if tags != "" {
		args = append(args, "-tags="+tags)
	}
	args = append(args, patterns...)
	goBin := filepath.Join(goroot, "bin", "go")
	cmd := exec.CommandContext(ctx, goBin, args...)
	cmd.Dir = dir

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go list deps: %w\n%s", err, stderr.String())
	}

	return decodeGoListDeps(&stdout)
}

// decodeGoListDeps parses the JSON stream produced by `go list -deps -test -json`
// into per-directory production and test dependency closures.
func decodeGoListDeps(r io.Reader) (*PackageDeps, error) {
	entries, err := parseGoListDeps(r)
	if err != nil {
		return nil, err
	}
	return buildPackageDeps(entries), nil
}

func parseGoListDeps(r io.Reader) ([]goListDepJSON, error) {
	var entries []goListDepJSON
	dec := json.NewDecoder(r)
	for dec.More() {
		var p goListDepJSON
		if err := dec.Decode(&p); err != nil {
			return nil, fmt.Errorf("parsing go list deps output: %w", err)
		}
		if p.Error != nil {
			return nil, fmt.Errorf("go list deps error for %s: %s", p.ImportPath, p.Error.Err)
		}
		entries = append(entries, p)
	}
	return entries, nil
}

func indexLocalPackages(entries []goListDepJSON) (prodEntries, testEntries []goListDepJSON, dirByImport map[string]string, embedFiles map[string][]string) {
	dirByImport = make(map[string]string)
	embedFiles = make(map[string][]string)
	for _, p := range entries {
		if p.ForTest != "" {
			testEntries = append(testEntries, p)
			continue
		}
		// Synthetic test-main binaries (ImportPath "<pkg>.test", ForTest "")
		// carry the test binary's combined Deps under the package's Dir;
		// skip them so test imports never leak into ProdDeps.
		if strings.HasSuffix(p.ImportPath, ".test") || !isLocalPkg(p) {
			continue
		}
		dirByImport[p.ImportPath] = p.Dir
		if len(p.EmbedFiles) > 0 {
			embedFiles[p.Dir] = p.EmbedFiles
		}
		prodEntries = append(prodEntries, p)
	}
	return prodEntries, testEntries, dirByImport, embedFiles
}

func buildPackageDeps(entries []goListDepJSON) *PackageDeps {
	prodEntries, testEntries, dirByImport, embedFiles := indexLocalPackages(entries)

	prodDeps := make(map[string][]string)
	testDepSets := make(map[string]map[string]struct{})
	for _, p := range prodEntries {
		deps := localDepDirs(p.Dir, p.Deps, dirByImport)
		if len(deps) > 0 {
			prodDeps[p.Dir] = deps
			addDirSet(testDepSets, p.Dir, deps)
		}
	}
	for _, p := range testEntries {
		ownerDir, ok := dirByImport[p.ForTest]
		if !ok {
			continue
		}
		deps := localDepDirs(ownerDir, p.Deps, dirByImport)
		if len(deps) > 0 {
			addDirSet(testDepSets, ownerDir, deps)
		}
	}

	testDeps := make(map[string][]string, len(testDepSets))
	for ownerDir, set := range testDepSets {
		testDeps[ownerDir] = sortedKeys(set)
	}

	return &PackageDeps{
		ProdDeps:   prodDeps,
		TestDeps:   testDeps,
		EmbedFiles: embedFiles,
	}
}

func sortedKeys(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// isLocalPkg reports whether p is a mutable local package whose files on
// disk can change without editing go.mod/go.sum: either part of a main
// module or targeted by a filesystem `replace` directive (empty Version).
func isLocalPkg(p goListDepJSON) bool {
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
	var out []string
	for _, dep := range deps {
		imp, _, _ := strings.Cut(dep, " ")
		depDir, ok := dirByImport[imp]
		if !ok || depDir == ownerDir {
			continue
		}
		if _, dup := seen[depDir]; dup {
			continue
		}
		seen[depDir] = struct{}{}
		out = append(out, depDir)
	}
	slices.Sort(out)
	return out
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
