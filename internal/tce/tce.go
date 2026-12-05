// Package tce implements Trivial Compiler Equivalence detection: a
// surviving (LIVED) mutant is provably equivalent to the original when
// the Go compiler produces identical generated code for the mutated and
// the original source. Such a mutant can never change behavior, so it can
// never be killed by any test — it's noise, not a test gap.
//
// The check compiles the package twice with assembly emission scoped to
// that package (`go build -gcflags=<importpath>=-S`), once for the
// original (the reference) and once for the mutant (via `-overlay`), and
// compares the normalized assembly. Identical assembly ⇒ identical
// machine code ⇒ provably equivalent.
//
// Soundness: the failure mode is one-sided. Any real difference in the
// generated code (including data symbols and string/numeric constants,
// which `-S` dumps) diverges the hash, so a killable mutant is never
// declared equivalent. A truly-equivalent mutant whose assembly happens to
// differ is simply left LIVED (under-detection, the safe direction).
//
// The verdict is meaningful only for the host build configuration
// (toolchain, GOOS/GOARCH/GOEXPERIMENT) — the same one the tests run
// under — which is why the cache gates equivalence reuse on the Go
// toolchain.
package tce

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"

	"github.com/gomutants/gomutants/internal/mutator"
	"github.com/gomutants/gomutants/internal/patch"
	"github.com/gomutants/gomutants/internal/proctree"
)

// execCommandContext and writeOverlayFunc are package-level indirections so
// tests can drive subprocess and I/O failure paths cleanly.
var (
	execCommandContext = exec.CommandContext
	writeOverlayFunc   = patch.WriteOverlay
)

// Detector memoizes per-package reference assembly hashes and checks
// mutants for compiler equivalence. Safe for concurrent use: the
// per-package reference memo is guarded by mu, and each Check writes to
// caller-owned temp files.
type Detector struct {
	projectDir string
	tags       string            // forwarded as -tags= (empty omits)
	srcCache   map[string][]byte // shared, read-only production sources

	mu   sync.Mutex
	refs map[string]*refResult // import path -> memoized reference hash
}

// refResult memoizes one package's reference assembly hash. once ensures
// the reference is compiled exactly once even under concurrent Checks.
type refResult struct {
	once sync.Once
	hash string
	err  error
}

// NewDetector creates a Detector. srcCache is the in-memory production
// source map (absolute path -> bytes) reused from the run; tags mirrors
// the run's --tags so build-constrained packages compile identically to
// how they were tested.
func NewDetector(projectDir, tags string, srcCache map[string][]byte) *Detector {
	return &Detector{
		projectDir: projectDir,
		tags:       tags,
		srcCache:   srcCache,
		refs:       make(map[string]*refResult),
	}
}

// referenceHash returns the normalized reference-assembly hash for
// importPath, compiling the original (unmutated) package once and
// memoizing the result. A sticky error means we never retry a package
// whose reference build fails (e.g. cgo / hand-written .s) — its
// survivors are simply left LIVED.
func (d *Detector) referenceHash(ctx context.Context, importPath string) (string, error) {
	d.mu.Lock()
	r := d.refs[importPath]
	if r == nil {
		r = &refResult{}
		d.refs[importPath] = r
	}
	d.mu.Unlock()

	r.once.Do(func() {
		r.hash, r.err = d.compileHash(ctx, importPath, "")
	})
	return r.hash, r.err
}

// Check reports whether mutant m is equivalent to the original. It applies
// m's byte patch to tmpSrcPath, through patch.ApplyMutant as the test run
// does so both compile the same bytes, writes an overlay mapping the original
// source path to that temp file, compiles the package with the same -S
// flag plus -overlay, and compares the normalized assembly to the package
// reference. tmpSrcPath and overlayPath are the caller's stable temp files
// (one set per worker goroutine) so concurrent Checks don't collide.
func (d *Detector) Check(ctx context.Context, m mutator.Mutant, tmpSrcPath, overlayPath string) (bool, error) {
	// Cheap local prep first, so a malformed mutant never pays for the
	// (memoized) reference compile.
	original, ok := d.srcCache[m.File]
	if !ok {
		return false, fmt.Errorf("tce: source not cached: %s", m.File)
	}
	patched, err := patch.ApplyMutant(m.File, original, m.StartOffset, m.EndOffset, m.Replacement)
	if err != nil {
		return false, err
	}
	if err := writeOverlayFunc(tmpSrcPath, overlayPath, m.File, patched); err != nil {
		return false, err
	}
	ref, err := d.referenceHash(ctx, m.Pkg)
	if err != nil {
		return false, err
	}
	h, err := d.compileHash(ctx, m.Pkg, overlayPath)
	if err != nil {
		return false, err
	}
	return h == ref, nil
}

// compileHash runs `go build` with package-scoped `-S` (plus -overlay when
// overlayPath is non-empty) and returns the normalized assembly hash.
func (d *Detector) compileHash(ctx context.Context, importPath, overlayPath string) (string, error) {
	cmd := execCommandContext(ctx, "go", buildArgs(importPath, overlayPath, d.tags)...)
	cmd.Dir = d.projectDir
	proctree.Bound(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("tce: go build -S %s: %w\n%s", importPath, err, stderr.String())
	}
	return normalizeAsm(stderr.Bytes(), importPath), nil
}

// buildArgs assembles the `go build` argv. `-S` is emitted to stderr and
// scoped to importPath so dependencies/stdlib produce no assembly noise.
// `-o os.DevNull` discards any output binary (a main package would
// otherwise litter the working directory).
func buildArgs(importPath, overlayPath, tags string) []string {
	args := []string{"build", "-o", os.DevNull, "-gcflags=" + importPath + "=-S"}
	if overlayPath != "" {
		args = append(args, "-overlay="+overlayPath)
	}
	if tags != "" {
		args = append(args, "-tags="+tags)
	}
	return append(args, importPath)
}

// normalizeAsm hashes the `-S` assembly after dropping the single
// `# <importpath>` package-header line and trailing whitespace.
func normalizeAsm(b []byte, importPath string) string {
	header := append([]byte("# "), importPath...)
	h := sha256.New()
	for line := range bytes.SplitSeq(b, []byte("\n")) {
		line = bytes.TrimRight(line, " \t\r")
		if bytes.Equal(line, header) {
			continue
		}
		h.Write(line)
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Run checks every StatusLived mutant for compiler equivalence in
// parallel, flipping matches to StatusEquivalent in place and returning
// how many it flipped. Mutants that error or aren't equivalent stay LIVED.
// onResult (may be nil) is invoked once per checked mutant, serialized with
// the status writes so a non-concurrent sink that reads the whole slice
// (e.g. a cache checkpoint) is safe. Honors ctx cancellation.
func (d *Detector) Run(ctx context.Context, mutants []mutator.Mutant, workers int, tmpDir string, onResult func(mutator.Mutant)) int {
	var lived []int
	for i := range mutants {
		if mutants[i].Status == mutator.StatusLived {
			lived = append(lived, i)
		}
	}
	// Sort by (Pkg, File, StartOffset) so consecutive survivors share the
	// per-package reference compile and the dependency build cache.
	slices.SortStableFunc(lived, func(a, b int) int {
		return mutator.CompareMutant(mutants[a], mutants[b])
	})

	// gomutants:disable-next-line INTEGER_INCREMENT reason="raising the floor from 1 to 2 still clamps to a worker count >=1 that processes the same survivors, so it's observably equivalent; the killable decrement (floor 0 → no workers) is pinned by the workers=0 test"
	workers = max(1, workers)
	work := make(chan int, len(lived))
	for _, idx := range lived {
		work <- idx
	}
	close(work)

	var (
		outMu sync.Mutex
		wg    sync.WaitGroup
	)
	for w := range workers {
		tmpSrc := filepath.Join(tmpDir, fmt.Sprintf("tce-%d.go", w))
		overlayPath := filepath.Join(tmpDir, fmt.Sprintf("tce-overlay-%d.json", w))
		wg.Go(func() {
			d.runWorker(ctx, mutants, work, tmpSrc, overlayPath, &outMu, onResult)
		})
	}
	wg.Wait()

	equivalent := 0
	for _, idx := range lived {
		if mutants[idx].Status == mutator.StatusEquivalent {
			equivalent++
		}
	}
	return equivalent
}

func (d *Detector) runWorker(ctx context.Context, mutants []mutator.Mutant, work <-chan int, tmpSrc, overlayPath string, outMu *sync.Mutex, onResult func(mutator.Mutant)) {
	for idx := range work {
		if ctx.Err() != nil {
			return
		}
		eq, _ := d.Check(ctx, mutants[idx], tmpSrc, overlayPath)
		outMu.Lock()
		if eq {
			mutants[idx].Status = mutator.StatusEquivalent
		}
		if onResult != nil {
			onResult(mutants[idx])
		}
		outMu.Unlock()
	}
}
