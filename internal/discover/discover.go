package discover

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gomutants/gomutants/internal/coverage"
	"github.com/gomutants/gomutants/internal/mutator"
)

// Package holds resolved package info from go list. Imports/TestImports/
// XTestImports carry the production, in-package-test, and external-test
// import paths respectively; the integration-mode reverse-dependency closure
// reads them (test imports are how an importing package's test reaches a
// target).
type Package struct {
	Dir          string   // Absolute directory path.
	ImportPath   string   // e.g. "github.com/gomutants/gomutants/internal/discover"
	GoFiles      []string // .go source files (base names).
	TestGoFiles  []string // _test.go files (base names).
	Imports      []string // production imports.
	TestImports  []string // imports of in-package (_test.go) test files.
	XTestImports []string // imports of external (foo_test) test files.
	// EmbedFiles lists the files the package's production //go:embed
	// directives pull in, as Dir-relative slash paths (go list resolves the
	// patterns for us, so `all:`, globs and directory trees need no
	// reimplementation here). The incremental cache hashes them alongside
	// the package's .go files: embedded data decides test outcomes exactly
	// as source does.
	EmbedFiles []string
}

type goListModuleJSON struct {
	Main    bool `json:"Main"`
	Replace *struct {
		Version string `json:"Version"`
	} `json:"Replace"`
}

// goListPkg mirrors the fields we decode from `go list -json` (both plain
// package resolution and `-deps -test` dependency resolution). Embedding
// Package lets encoding/json populate all eight Package fields directly.
type goListPkg struct {
	Package
	ForTest  string            `json:"ForTest"`
	Standard bool              `json:"Standard"`
	Module   *goListModuleJSON `json:"Module"`
	Deps     []string          `json:"Deps"`
	Error    *struct {
		Err string `json:"Err"`
	} `json:"Error"`
}

// execCmd runs bin with args in dir and returns its captured stdout, stderr,
// and run error.
func execCmd(ctx context.Context, dir, bin string, args ...string) (stdout []byte, stderr string, err error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return outBuf.Bytes(), errBuf.String(), err
}

// runGoList executes `<goBin> list <extraArgs...> -json [-tags=...] <patterns...>`
// in dir and decodes the resulting JSON stream.
func runGoList(ctx context.Context, goBin, dir, errPrefix string, extraArgs, patterns []string, tags string) ([]goListPkg, error) {
	args := append([]string{"list"}, extraArgs...)
	args = append(args, "-json")
	if tags != "" {
		args = append(args, "-tags="+tags)
	}
	args = append(args, patterns...)
	stdout, stderr, err := execCmd(ctx, dir, goBin, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w\n%s", errPrefix, err, stderr)
	}
	return decodeGoList(bytes.NewReader(stdout))
}

// decodeGoList parses the JSON stream produced by `go list -json`.
func decodeGoList(r io.Reader) ([]goListPkg, error) {
	var pkgs []goListPkg
	dec := json.NewDecoder(r)
	for dec.More() {
		var p goListPkg
		if err := dec.Decode(&p); err != nil {
			return nil, fmt.Errorf("parsing go list output: %w", err)
		}
		if p.Error != nil {
			return nil, fmt.Errorf("go list error for %s: %s", p.ImportPath, p.Error.Err)
		}
		pkgs = append(pkgs, p)
	}
	return pkgs, nil
}

// ResolvePackages runs `go list -json` to resolve package patterns. tags,
// when non-empty, is forwarded as `-tags=<value>` so packages whose only
// files are behind matching build constraints are still resolved.
func ResolvePackages(ctx context.Context, dir string, patterns []string, tags string) ([]Package, error) {
	raw, err := runGoList(ctx, "go", dir, "go list", nil, patterns, tags)
	if err != nil {
		return nil, err
	}
	pkgs := make([]Package, len(raw))
	for i, p := range raw {
		pkgs[i] = p.Package
	}
	return pkgs, nil
}

// ParsedFile is a cached source file: bytes plus the AST parsed with
// parser.ParseComments. FilterByDirectives and FilterByCalls reuse both so
// they don't re-read or re-parse during filtering.
type ParsedFile struct {
	Src  []byte
	File *ast.File
}

// Result is the discovery output: the candidate mutants plus the per-file
// parse cache keyed by absolute path.
type Result struct {
	Mutants []mutator.Mutant
	Files   map[string]*ParsedFile
}

// readFileBytesFunc is swappable for testing.
var readFileBytesFunc = os.ReadFile

// Discover walks the given packages, parses each source file, invokes all
// mutators, and returns a sorted list of Mutants with sequential IDs
// alongside the parse cache so downstream filters can reuse the AST.
// moduleRoot is the absolute path to the project root. Warnings for
// unparseable files go to warn (or os.Stderr when warn is nil).
func Discover(fset *token.FileSet, pkgs []Package, mutators []mutator.Mutator, moduleRoot string, warn io.Writer) *Result {
	if warn == nil {
		warn = os.Stderr
	}
	var allCandidates []mutator.MutantCandidate
	files := make(map[string]*ParsedFile)
	filePkg := make(map[string]string)
	// Function spans per file, for resolving each candidate's stable-ID
	// anchor. Kept local rather than on ParsedFile so the parse cache's
	// contract stays unchanged.
	spansByFile := make(map[string][]funcSpan)

	for _, pkg := range pkgs {
		for _, filename := range pkg.GoFiles {
			absPath := filepath.Join(pkg.Dir, filename)
			filePkg[absPath] = pkg.ImportPath
			src, file, err := parseFile(fset, absPath)
			if err != nil {
				// Soft failure: skip unparseable files. Log so silent
				// skips don't hide classifier-blindspots in reports.
				fmt.Fprintf(warn, "gomutants: skipping unparseable %s: %v\n", absPath, err)
				continue
			}
			files[absPath] = &ParsedFile{Src: src, File: file}
			spansByFile[absPath] = funcSpans(fset, file)
			for _, m := range mutators {
				allCandidates = append(allCandidates, m.Discover(fset, file, src)...)
			}
		}
	}

	// Sort into a total order: deterministic output, and the order the
	// stable-ID ordinals below are counted in. EndOffset separates nested
	// same-start spans innermost-first; Replacement breaks identical-span ties.
	slices.SortFunc(allCandidates, func(a, b mutator.MutantCandidate) int {
		return cmp.Or(
			cmp.Compare(a.Pos.Filename, b.Pos.Filename),
			cmp.Compare(a.Pos.Line, b.Pos.Line),
			cmp.Compare(a.Pos.Column, b.Pos.Column),
			cmp.Compare(a.Type, b.Type),
			cmp.Compare(a.EndOffset, b.EndOffset),
			cmp.Compare(a.Replacement, b.Replacement),
		)
	})

	// Find common import path prefix for gremlins-compatible relative paths.
	// e.g. if all packages are under "github.com/foo/bar/pkg/diffyml",
	// then RelFile for "github.com/foo/bar/pkg/diffyml/cli/cli.go" is "cli/cli.go".
	commonPrefix := longestCommonPrefix(pkgs)

	// Convert candidates to mutants. The loop runs in total sorted order,
	// so the per-group ordinals feeding stable IDs are deterministic.
	mutants := make([]mutator.Mutant, len(allCandidates))
	ordinals := make(map[ordinalKey]int)
	for i, c := range allCandidates {
		absPath := c.Pos.Filename
		pkg := filePkg[absPath]

		// Compute gremlins-compatible relative path: strip common prefix from ImportPath.
		relPath := computeRelFile(commonPrefix, pkg, absPath, moduleRoot)

		// Coverage profile path: ImportPath/filename.
		coverageFile := pkg + "/" + filepath.Base(absPath)

		key := ordinalKey{
			file:   relSlashPath(moduleRoot, absPath),
			anchor: anchorFor(spansByFile[absPath], c.Pos.Offset),
			typ:    c.Type,
		}
		ordinals[key]++

		mutants[i] = mutator.Mutant{
			ID:           i + 1,
			StableID:     stableID(key, ordinals[key]),
			Type:         c.Type,
			File:         absPath,
			RelFile:      relPath,
			Line:         c.Pos.Line,
			Col:          c.Pos.Column,
			Original:     c.Original,
			Replacement:  c.Replacement,
			StartOffset:  c.StartOffset,
			EndOffset:    c.EndOffset,
			CoverageFile: coverageFile,
			Status:       mutator.StatusPending,
			Pkg:          pkg,
		}
	}

	return &Result{Mutants: mutants, Files: files}
}

// parseFile reads and parses one file with parser.ParseComments so the
// returned *ast.File can be reused by downstream filters without re-parsing.
//
// The read error is wrapped with a "read <path>:" prefix so callers know
// which file failed and so dropping the early return cannot silently fall
// through to parser.ParseFile re-reading path from disk.
func parseFile(fset *token.FileSet, path string) ([]byte, *ast.File, error) {
	src, err := readFileBytesFunc(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", path, err)
	}
	file, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return nil, nil, err
	}
	return src, file, nil
}

// PreReadFiles reads all source files from the given packages into memory.
// Returns a map from absolute path to file contents.
//
// A file already in parsed (Discover's parse cache) contributes the bytes
// it was parsed from rather than a fresh read. Mutant offsets were computed
// against those bytes, so overlays built from them patch the right place
// even if the file changed on disk since discovery. Only files Discover
// skipped are read from disk.
func PreReadFiles(pkgs []Package, parsed map[string]*ParsedFile) (map[string][]byte, error) {
	files := make(map[string][]byte)
	for _, pkg := range pkgs {
		for _, filename := range pkg.GoFiles {
			absPath := filepath.Join(pkg.Dir, filename)
			if _, ok := files[absPath]; ok {
				continue
			}
			if pf, ok := parsed[absPath]; ok {
				files[absPath] = pf.Src
				continue
			}
			data, err := readFileBytesFunc(absPath)
			if err != nil {
				return nil, err
			}
			files[absPath] = data
		}
	}
	return files, nil
}

// FilterByCoverage marks pending mutants whose positions are not covered by
// profile as StatusNotCovered.
//
// A position is considered covered if (a) it sits inside a block with
// Count > 0, or (b) the file has at least one Count > 0 block AND the
// position sits outside every block in the profile. Positions inside a
// Count == 0 block remain uncovered.
func FilterByCoverage(mutants []mutator.Mutant, profile *coverage.Profile) {
	for i := range mutants {
		if mutants[i].Status != mutator.StatusPending {
			continue
		}
		if mutants[i].CoverageFile == "" || !profile.CoversPosition(mutants[i].CoverageFile, mutants[i].Line, mutants[i].Col) {
			mutants[i].Status = mutator.StatusNotCovered
		}
	}
}

// computeRelFile produces a gremlins-compatible module-relative path.
// If the candidate's package shares the common prefix, we strip it and
// append the file base; otherwise we fall back to filepath.Rel against
// moduleRoot.
func computeRelFile(commonPrefix, pkg, absPath, moduleRoot string) string {
	if commonPrefix != "" && strings.HasPrefix(pkg, commonPrefix) {
		sub := strings.TrimPrefix(pkg, commonPrefix)
		sub = strings.TrimPrefix(sub, "/")
		if sub == "" {
			return filepath.Base(absPath)
		}
		return sub + "/" + filepath.Base(absPath)
	}
	rel, _ := filepath.Rel(moduleRoot, absPath)
	return rel
}

// longestCommonPrefix finds the longest common import path prefix across all packages.
func longestCommonPrefix(pkgs []Package) string {
	if len(pkgs) == 0 {
		return ""
	}
	prefix := pkgs[0].ImportPath
	for _, p := range pkgs[1:] {
		for !strings.HasPrefix(p.ImportPath, prefix) {
			slash := strings.LastIndex(prefix, "/")
			if slash == -1 {
				return ""
			}
			prefix = prefix[:slash]
		}
	}
	return prefix
}
