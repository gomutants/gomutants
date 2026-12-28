package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/token"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/gomutants/gomutants/internal/cache"
	"github.com/gomutants/gomutants/internal/config"
	"github.com/gomutants/gomutants/internal/coverage"
	"github.com/gomutants/gomutants/internal/discover"
	"github.com/gomutants/gomutants/internal/mutator"
	"github.com/gomutants/gomutants/internal/report"
	"github.com/gomutants/gomutants/internal/runner"
	"github.com/gomutants/gomutants/internal/tce"
)

type poolRunConfig struct {
	workers    int
	exec       runner.ExecOpts
	policy     runner.TimeoutPolicy
	tmpDir     string
	srcCache   map[string][]byte
	projectDir string
	testMap    *coverage.TestMap
}

type tceRunConfig struct {
	projectDir string
	tags       string
	srcCache   map[string][]byte
	workers    int
	tmpDir     string
}

// Pipeline test seams local to pipeline.go.
var (
	timeSinceFunc  = time.Since
	gitRootFunc    = discover.GitRoot
	runGitDiffFunc = discover.RunGitDiff
	runPoolFunc    = func(ctx context.Context, cfg poolRunConfig, mutants []mutator.Mutant, onResult func(mutator.Mutant)) {
		runner.NewPool(cfg.workers, cfg.exec, cfg.policy, cfg.tmpDir, cfg.srcCache, cfg.projectDir, cfg.testMap).Run(ctx, mutants, onResult)
	}
	runTCEFunc = func(ctx context.Context, cfg tceRunConfig, mutants []mutator.Mutant, onResult func(mutator.Mutant)) int {
		return tce.NewDetector(cfg.projectDir, cfg.tags, cfg.srcCache).Run(ctx, mutants, cfg.workers, cfg.tmpDir, onResult)
	}
)

// mutationRun is the state one gomutants invocation carries from phase to
// phase. run() calls the phase methods in a fixed order; each method reads
// what earlier phases set and may set or narrow fields for later ones.
type mutationRun struct {
	cfg     config.Config
	opts    runOptions
	filters runFilters

	projectDir string
	goModule   string
	// goroot is the GOROOT of the toolchain that builds projectDir's
	// tests. Every run of a test binary gets its bin directory first on
	// PATH, as under `go test` (see gotest.BinaryEnv).
	goroot string
	// term prints the header, phase lines, per-mutant progress, and summary.
	term *report.Terminal

	enabledMutators []mutator.Mutator

	// Incremental-analysis cache; all nil/empty when --cache is off.
	loadedCache *cache.Cache
	hasher      *cache.Hasher

	// Baseline ratchet state; all nil/false when --baseline is unset.
	loadedBaseline *report.Baseline
	baselineExists bool
	baselineDiff   *report.BaselineDiff
	// goToolchain fingerprints the project's `go` (its `go version`
	// string). It joins the cache metadata gate because EQUIVALENT
	// verdicts are decided by the compiler, and feeds the coverage-key
	// toolchain dimension. Computed once, only when caching is on.
	goToolchain string

	pkgs       []discover.Package
	allPkgDirs []string // unique package dirs before --exclude-files (keeps excluded suites in scope)
	// excludedFiles records module-relative slash paths dropped by --exclude-files,
	// stamped into ShardScope for merge-time --baseline-update fidelity.
	excludedFiles []string
	// shardPkgs, shardEmpty, and totalDiscovered are populated by selectShardScope
	// and discoverMutants when --shard is active.
	shardPkgs       []discover.Package
	shardEmpty      bool
	totalDiscovered int
	// mutants is set by discoverMutants, narrowed by its filters, and
	// given its verdicts in place by pool.Run.
	mutants []mutator.Mutant
	// runTarget is the one mutant --run-mutant-id names. It points into
	// mutants, so it carries the verdict pool.Run records; nil on every
	// other run.
	runTarget *mutator.Mutant
	// earlyTarget is the mutant checkRunMutantID resolved the id to,
	// before coverage and the baseline. discoverMutants resolves the id
	// again and refuses to measure anything else.
	earlyTarget mutator.Mutant
	// suppressed holds every mutant a directive or --exclude-calls
	// removed; callSuppressed is the --exclude-calls share of it.
	suppressed     []discover.Suppression
	callSuppressed []discover.Suppression
	pendingCount   int

	// --changed-since's repository root and changed line ranges, read
	// once by changedLines. Under --run-mutant-id both the pre-check and
	// the discovery after the baseline filter by them, and must agree: a
	// branch the ref names can move between the two.
	diffLoaded bool
	diffRoot   string
	diffRanges map[string][]discover.LineRange

	// Coverage scope: the patterns `go test` runs, the -coverpkg it
	// passes, and the directories of the packages those tests live in.
	// Widened to the reverse-dependency closure under --integration.
	coveragePatterns []string
	coverPkgEff      string
	rDirs            []string

	tmpDir     string
	coverStart time.Time
	// profile is cleared once discoverMutants has filtered by coverage,
	// profileBytes once runMutants has stamped it into the cache.
	// coverFromCache marks a profile the cache already holds under
	// coverageKey, which runMutants then has no reason to stamp.
	profile        *coverage.Profile
	profileBytes   []byte
	coverFromCache bool
	coverageKey    string
	testTimeout    time.Duration
	srcCache       map[string][]byte
	testMap        *coverage.TestMap

	lastCheckpoint time.Time
}

// setup locates the module, loads the incremental cache, selects the
// enabled mutators and prints the run header.
func (mr *mutationRun) setup(ctx context.Context) error {
	var err error
	packages := mr.opts.packages

	// Determine project directory (current working directory).
	mr.projectDir, err = getwdFunc()
	if err != nil {
		return fmt.Errorf("getting working directory: %w", err)
	}

	// Read go module name from go.mod.
	mr.goModule, err = readModuleName(mr.projectDir)
	if err != nil {
		return err
	}

	// Asked from the project, so a go.mod toolchain line that switches
	// toolchains names the one the tests are built with.
	mr.goroot, err = goRootFunc(ctx, mr.projectDir)
	if err != nil {
		return fmt.Errorf("resolving GOROOT: %w", err)
	}

	// Validate and load the baseline early so missing, malformed, or
	// wrong-module baseline files fail fast (exit 2) before coverage or
	// mutation testing runs.
	if mr.cfg.Baseline != "" && !mr.cfg.DryRun {
		if err := mr.loadBaseline(); err != nil {
			return err
		}
	}

	// Load the cache early so the coverage phase can short-circuit on a
	// matching profile key. The per-mutant Lookup runs later off the same
	// *Cache; load failures fall through to a nil cache, which the rest
	// of the pipeline treats as "no cache at all".
	if mr.cfg.Cache != "" {
		mr.goToolchain = goVersionFunc(ctx)
		mr.loadedCache = cacheLoadFunc(mr.cfg.Cache, mr.goModule, cacheToolVersion(), mr.cfg.Tags, mr.cfg.CanonicalTestFlags(), mr.goToolchain)
	}

	// Get enabled mutators. Validate names first so a typo in --only /
	// --disable (or in the config file) surfaces as a stderr warning
	// instead of a silent filter miss. EnabledMutators already ignores
	// unknown names; warning is purely additive.
	reg := mutator.NewRegistry()
	unknownOnly := reg.UnknownNames(mr.cfg.Only)
	unknownDisable := reg.UnknownNames(mr.cfg.Disable)
	for _, n := range unknownOnly {
		fmt.Fprintf(stderr, "gomutants: unknown mutator %q in --only (ignored)\n", n)
	}
	for _, n := range unknownDisable {
		fmt.Fprintf(stderr, "gomutants: unknown mutator %q in --disable (ignored)\n", n)
	}
	if len(unknownOnly)+len(unknownDisable) > 0 {
		fmt.Fprintln(stderr, `gomutants: run "gomutants --list-mutators" to see valid mutator names`)
	}
	mr.enabledMutators = reg.EnabledMutators(mr.cfg.Only, mr.cfg.Disable)
	mr.coverStart = time.Now()

	mr.term = report.NewTerminal(stdout, 0, mr.cfg.Verbose, mr.cfg.Quiet)
	mr.term.ShardHeader(effectiveVersion(), fmt.Sprintf("%v", packages), mr.opts.shard.String(), mr.cfg.Workers, len(mr.enabledMutators))
	return nil
}

// resolvePackages resolves the package patterns and applies
// --exclude-files.
func (mr *mutationRun) resolvePackages(ctx context.Context) error {
	var err error
	packages := mr.opts.packages

	mr.term.Phase("Resolving packages...")
	mr.pkgs, err = resolvePackagesFunc(ctx, mr.projectDir, packages, mr.cfg.Tags)
	if err != nil {
		return err
	}
	mr.allPkgDirs = dirsOfPackages(mr.pkgs)
	mr.pkgs, mr.excludedFiles = discover.ApplyExcludesDetailed(mr.pkgs, mr.filters.excluder, mr.projectDir)
	slices.Sort(mr.excludedFiles)
	resolveMsg := fmt.Sprintf("done (%d packages)", len(mr.pkgs))
	if len(mr.excludedFiles) > 0 {
		resolveMsg = fmt.Sprintf("done (%d packages, %d files excluded)", len(mr.pkgs), len(mr.excludedFiles))
	}
	mr.term.PhaseDone(resolveMsg)
	return nil
}

// checkRunMutantID, under --run-mutant-id, fails fast when the id names
// no mutant, more than one, or one that --changed-since, a directive or
// --exclude-calls drops. None of that needs coverage, so a typo, a stale
// id or a suppressed target costs nothing to diagnose here; left to
// discoverMutants, it would charge a full `go test -cover` plus a baseline
// run first — on the one flag whose purpose is to avoid paying for the
// whole package. Only the files the id could name are parsed.
//
// The parse is thrown away: discoverMutants parses again after the
// baseline, so the bytes the overlays patch are no older than the sibling
// files and the TCE reference build, which both read from disk.
//
// discoverMutants parses the same files, so it prints their warnings —
// an unparseable file, a malformed directive. This check holds them back,
// and prints them only when it fails and discoverMutants never runs; one
// may well be why it failed.
func (mr *mutationRun) checkRunMutantID(ctx context.Context) error {
	id := mr.cfg.RunMutantID
	if id == "" {
		return nil
	}
	scope := mr.discoveryPkgs()
	if !slices.ContainsFunc(scope, func(p discover.Package) bool { return len(p.GoFiles) > 0 }) {
		return usageError(fmt.Errorf(
			"no mutant matches --run-mutant-id %q: no source file in the resolved packages has a path it could name; check the package argument and that the id came from a report for this revision",
			id))
	}
	var warnings bytes.Buffer
	err := mr.resolveEarlyTarget(ctx, scope, &warnings)
	if err != nil {
		_, _ = stderr.Write(warnings.Bytes())
	}
	return err
}

// resolveEarlyTarget is checkRunMutantID's parse and filters, with every
// warning written to warn.
func (mr *mutationRun) resolveEarlyTarget(ctx context.Context, scope []discover.Package, warn io.Writer) error {
	id := mr.cfg.RunMutantID
	fset := token.NewFileSet()
	found := discover.Discover(fset, scope, mr.enabledMutators, mr.projectDir, warn)
	target, err := discover.FilterByStableID(found.Mutants, id)
	if err != nil {
		return usageError(err)
	}
	kept, dirSuppressed, callSuppressed, err := mr.filterBySource(ctx, fset, target, found.Files, warn)
	if err != nil {
		return err
	}
	if len(kept) == 0 {
		return usageError(runMutantDroppedError(id, mr.cfg.ChangedSince, append(dirSuppressed, callSuppressed...)))
	}
	mr.earlyTarget = target[0]
	return nil
}

// selectShardScope performs a fast AST+source-filter pass when --shard is
// active to determine which packages hold mutants assigned to this shard.
// Knowing shardPkgs upfront lets resolveCoverageScope, collectCoverage,
// measureBaseline, and buildTestMap prune out packages belonging solely to
// other shards (or skip setup entirely for an empty shard). The parse ASTs
// are discarded so discoverMutants still re-reads fresh bytes after baseline.
func (mr *mutationRun) selectShardScope(ctx context.Context) error {
	if !mr.opts.shard.Active() {
		return nil
	}
	var warnings bytes.Buffer
	fset := token.NewFileSet()
	found := discover.Discover(fset, mr.pkgs, mr.enabledMutators, mr.projectDir, &warnings)
	kept, _, _, err := mr.filterBySource(ctx, fset, found.Mutants, found.Files, &warnings)
	if err != nil {
		_, _ = stderr.Write(warnings.Bytes())
		return err
	}
	sliced := discover.PartitionMutants(kept, mr.opts.shard)
	mr.shardPkgs = discover.PackagesForMutants(mr.pkgs, sliced)
	mr.shardEmpty = len(sliced) == 0
	return nil
}

func importPathsOfPackages(pkgs []discover.Package) []string {
	paths := make([]string, 0, len(pkgs))
	for _, p := range pkgs {
		paths = append(paths, p.ImportPath)
	}
	return paths
}

// discoveryPkgs is what discovery parses: every resolved package, narrowed
// under --run-mutant-id to the files the id could name. No other file can
// hold the target, and the narrowed set yields the identical mutant (see
// ScopeToStableID), so the run need not parse and walk the whole module
// to keep one mutant of it.
func (mr *mutationRun) discoveryPkgs() []discover.Package {
	if mr.cfg.RunMutantID == "" {
		return mr.pkgs
	}
	return discover.ScopeToStableID(mr.pkgs, mr.cfg.RunMutantID, mr.projectDir)
}

// checkSameRunTarget fails when the id, resolved again after the
// baseline, names a different mutant than checkRunMutantID found. An edit
// in between can do that without making the id unknown or ambiguous: a
// prefix that now matches another mutant, or a new expression above the
// target that shifts every ordinal after it. Measuring the newcomer would
// answer a question nobody asked. A target that merely moved fails too —
// its code is no longer the code the id was looked up for.
func (mr *mutationRun) checkSameRunTarget(m mutator.Mutant) error {
	e := mr.earlyTarget
	if m.StableID == e.StableID && m.Line == e.Line && m.Col == e.Col && m.Original == e.Original {
		return nil
	}
	return fmt.Errorf("--run-mutant-id %q named %s at %s:%d:%d before the baseline but %s at %s:%d:%d after it; the source changed during the run, run again",
		mr.cfg.RunMutantID, e.StableID, e.RelFile, e.Line, e.Col, m.StableID, m.RelFile, m.Line, m.Col)
}

// resolveCoverageScope fixes the packages coverage and the baseline run
// over, widening them to the reverse-dependency closure under
// --integration.
func (mr *mutationRun) resolveCoverageScope(ctx context.Context) {
	// Integration mode widens coverage collection, the baseline run, and the
	// per-test map to the reverse-dependency closure R of the target packages
	// (T) — so a mutant in T can be killed by a covering test in any package
	// that imports it — with -coverpkg pinned to T so those importing tests
	// record coverage on the mutated code. Mutant *discovery* stays on T.
	// Non-integration runs leave the patterns and -coverpkg untouched.
	mr.coveragePatterns = mr.opts.packages
	mr.coverPkgEff = mr.cfg.CoverPkg
	mr.rDirs = mr.allPkgDirs
	if mr.opts.shard.Active() {
		if mr.shardEmpty {
			mr.coveragePatterns = nil
			mr.rDirs = nil
			mr.coverPkgEff = ""
			return
		}
		if mr.cfg.Integration {
			mr.coveragePatterns, mr.rDirs, mr.coverPkgEff = integrationScope(ctx, mr.projectDir, mr.goModule, mr.shardPkgs, mr.cfg.Tags, stderr)
			return
		}
		if mr.cfg.CoverPkg == "" {
			mr.coveragePatterns = importPathsOfPackages(mr.shardPkgs)
			mr.rDirs = dirsOfPackages(mr.shardPkgs)
			return
		}
	}
	if mr.cfg.Integration {
		mr.coveragePatterns, mr.rDirs, mr.coverPkgEff = integrationScope(ctx, mr.projectDir, mr.goModule, mr.pkgs, mr.cfg.Tags, stderr)
	}
}

// resolveCacheDeps resolves the transitive local production and test
// dependency closures for every package in scope so pkg_hash, tests_hash,
// and the coverage key all invalidate when an imported package changes.
// On failure, caching is disabled for this run rather than risking stale
// cache hits or writing incomplete keys.
func (mr *mutationRun) resolveCacheDeps(ctx context.Context) {
	if mr.loadedCache == nil || len(mr.coveragePatterns) == 0 {
		return
	}
	patterns := mr.coveragePatterns
	if !mr.cfg.Integration && mr.coverPkgEff != "" {
		patterns = append(slices.Clone(patterns), strings.Split(mr.coverPkgEff, ",")...)
	}
	deps, err := resolveDepsFunc(ctx, mr.projectDir, mr.goroot, patterns, mr.cfg.Tags)
	if err != nil {
		fmt.Fprintf(stderr, "warning: resolving cache dependencies failed (%v); disabling cache for this run\n", err)
		mr.loadedCache = nil
		return
	}
	embeds := embedFilesByDir(mr.pkgs)
	maps.Copy(embeds, deps.EmbedFiles)
	var foreignSuites map[string][]string
	if mr.cfg.Integration || mr.cfg.CoverPkg != "" {
		foreignSuites = foreignSuitesByPkg(mr.rDirs, deps.TestDeps)
	}
	mr.hasher = cache.NewHasher(nil, cache.Deps{
		ProdDeps:      deps.ProdDeps,
		TestDeps:      deps.TestDeps,
		EmbedFiles:    embeds,
		ForeignSuites: foreignSuites,
	})
}

// makeTempDir creates the directory the coverage, test-map and mutant
// runs write into. run() removes it.
func (mr *mutationRun) makeTempDir() error {
	var err error
	mr.tmpDir, err = mkdirTempFunc("", "gomutants-*")
	if err != nil {
		return fmt.Errorf("creating temp dir: %w", err)
	}
	return nil
}

// collectCoverage produces the coverage profile, from the cache when its
// key matches and from a fresh `go test -coverprofile` run otherwise.
func (mr *mutationRun) collectCoverage(ctx context.Context) error {
	// With --cache enabled, the profile is memoized under a content-hash
	// key that fingerprints every input that can change
	// `go test -coverprofile` output (sources, go.mod/sum, toolchain, env,
	// -coverpkg). A key match parses the cached profile in-process and
	// skips the multi-second `go test` invocation.
	mr.term.Phase("Collecting coverage...")
	mr.coverStart = time.Now()
	if mr.shardEmpty {
		mr.term.PhaseDone("skipped (empty shard)")
		return nil
	}

	if mr.loadedCache != nil {
		mr.coverFromCache = mr.cachedCoverageProfile(ctx)
	}

	if mr.profile == nil {
		profilePath, rerr := runCoverageFunc(ctx, mr.projectDir, mr.coveragePatterns, mr.coverPkgEff, mr.cfg.Tags, mr.tmpDir, mr.cfg.TestFlagFields())
		if rerr != nil {
			return rerr
		}
		// Read the profile bytes once and reuse them for parsing + cache
		// persistence. Avoids a second file read at cache-write time.
		bs, rerr := os.ReadFile(profilePath)
		if rerr != nil {
			return fmt.Errorf("reading coverage profile: %w", rerr)
		}
		p, perr := parseBytesFunc(bs)
		if perr != nil {
			return perr
		}
		mr.profile = p
		mr.profileBytes = bs
	}

	coverSuffix := ""
	if mr.coverFromCache {
		coverSuffix = ", cached"
	}
	mr.term.PhaseDone(fmt.Sprintf("done (%s%s)", phaseDurationDisplay(time.Since(mr.coverStart)), coverSuffix))
	return nil
}

func (mr *mutationRun) coverageScopePkgs() []discover.Package {
	if mr.opts.shard.Active() && mr.cfg.CoverPkg == "" {
		return mr.shardPkgs
	}
	return mr.pkgs
}

// cachedCoverageProfile computes the coverage cache key and, when it
// matches the loaded cache, takes the profile from there. It reports
// whether it did; the key is recorded either way so the end of the run can
// stamp it into the cache.
func (mr *mutationRun) cachedCoverageProfile(ctx context.Context) bool {
	// Hash failures (unreadable file/dir) fall through to a fresh
	// coverage run rather than aborting — same conservative policy
	// as the per-mutant Lookup path.
	// In integration mode the coverage profile is produced by running R's
	// tests with -coverpkg=T, so the hash must fingerprint R's sources
	// (rDirs, which already include T) and the effective -coverpkg. The
	// distinct coverPkgEff value also keeps integration and
	// non-integration runs in separate cache namespaces.
	var (
		hashDirs []string
		derr     error
	)
	if mr.cfg.Integration {
		hashDirs = mr.rDirs
	} else {
		hashDirs, derr = coveragePkgDirs(ctx, mr.projectDir, mr.coverageScopePkgs(), mr.coverPkgEff, mr.cfg.Tags)
	}
	if derr == nil {
		toolchain := fmt.Sprintf("gomutants/%s|go/%s", runtime.Version(), mr.goToolchain)
		if k, herr := mr.hasher.HashCoverageInputs(cache.CoverageKeyInput{
			PkgDirs:     hashDirs,
			ProjectDir:  mr.projectDir,
			CoverPkg:    mr.coverPkgEff,
			Tags:        mr.cfg.Tags,
			TestFlags:   mr.cfg.CanonicalTestFlags(),
			Toolchain:   toolchain,
			EnvSnapshot: captureCoverageEnv(),
		}); herr == nil {
			mr.coverageKey = k
		}
	}
	if mr.coverageKey != "" && mr.coverageKey == mr.loadedCache.CoverageKey && mr.loadedCache.CoverageProfile != "" {
		if p, perr := parseBytesFunc([]byte(mr.loadedCache.CoverageProfile)); perr == nil {
			mr.profile = p
			return true
		}
	}
	return false
}

// measureBaseline times one unmutated test run and derives the global
// per-mutant timeout ceiling from it.
func (mr *mutationRun) measureBaseline(ctx context.Context) error {
	mr.term.Phase("Measuring baseline...")
	if mr.shardEmpty {
		mr.term.PhaseDone("skipped (empty shard)")
		return nil
	}
	baseline, err := measureBaselineFunc(ctx, mr.projectDir, mr.coveragePatterns, mr.cfg.Tags, mr.cfg.TestFlagFields())
	if err != nil {
		return err
	}
	mr.testTimeout = baseline * time.Duration(mr.cfg.TimeoutCoefficient)
	// Distinguish the displayed value: with adaptive sizing, testTimeout
	// is the upper-bound ceiling, not the deadline every mutant gets.
	// Without this, users see "timeout: 4m" and assume each mutant has
	// 4 minutes; in reality fast packages get sub-second deadlines.
	timeoutLabel := "timeout"
	if mr.cfg.AdaptiveTimeout {
		timeoutLabel = "ceiling"
	}
	mr.term.PhaseDone(fmt.Sprintf("done (%s, %s: %s)", phaseDurationDisplay(baseline), timeoutLabel, mr.testTimeout.Round(time.Second)))
	return nil
}

// discoverMutants parses the packages and applies the --run-mutant-id,
// --changed-since, directive, --exclude-calls and coverage filters to the
// mutants found. It returns the parse cache, every parsed file keyed by
// absolute path, for preReadSources; no later phase needs the ASTs, so the
// caller drops it once the source bytes are taken.
func (mr *mutationRun) discoverMutants(ctx context.Context) (map[string]*discover.ParsedFile, error) {
	mr.term.Phase("Discovering mutants...")
	fset := token.NewFileSet()
	found := discover.Discover(fset, mr.discoveryPkgs(), mr.enabledMutators, mr.projectDir, stderr)
	mr.mutants = found.Mutants
	if mr.cfg.RunMutantID != "" {
		// checkRunMutantID resolved the id against the source as it was
		// before coverage and the baseline; an edit since can change the
		// answer. Runs before every other filter so that "no mutant
		// matches this id" is diagnosed against everything discovered
		// rather than against whatever --changed-since happened to leave
		// behind. Both drop mutants, so the order doesn't change the
		// intersection.
		//
		// Every failure from here on is a runtime error, not a usage one:
		// checkRunMutantID accepted this id on this command line, so only
		// the source changing during the run can make it fail now, and
		// running again is the fix.
		var err error
		mr.mutants, err = discover.FilterByStableID(mr.mutants, mr.cfg.RunMutantID)
		if err != nil {
			return nil, err
		}
		if err := mr.checkSameRunTarget(mr.mutants[0]); err != nil {
			return nil, err
		}
	}
	var dirSuppressed []discover.Suppression
	var err error
	mr.mutants, dirSuppressed, mr.callSuppressed, err = mr.filterBySource(ctx, fset, mr.mutants, found.Files, stderr)
	if err != nil {
		return nil, err
	}
	if mr.opts.shard.Active() {
		mr.totalDiscovered = len(mr.mutants)
		mr.mutants = discover.PartitionMutants(mr.mutants, mr.opts.shard)
		dirSuppressed = discover.PartitionSuppressions(dirSuppressed, mr.opts.shard)
		mr.callSuppressed = discover.PartitionSuppressions(mr.callSuppressed, mr.opts.shard)
	}
	mr.suppressed = append(dirSuppressed, mr.callSuppressed...)
	// Coverage only sets a status, so it can run after the filters that
	// drop: it then skips the mutants they removed.
	if mr.profile != nil {
		discover.FilterByCoverage(mr.mutants, mr.profile)
		mr.profile = nil
	}
	if mr.cfg.Verbose {
		for _, s := range mr.suppressed {
			fmt.Fprintf(stderr, "suppressed %s at %s:%d (%s)\n",
				s.Mutant.Type, s.Mutant.RelFile, s.Mutant.Line, suppressionReason(s))
		}
	}
	// FilterByStableID resolved the id, but a later filter can still drop
	// what it found: checkRunMutantID ran the same filters, but an edit
	// since — a directive added during the baseline, say — can change
	// their answer. Without this the run would test nothing, print
	// "0 found" and exit 0 — indistinguishable, to a script reading the
	// exit code, from the mutant having been killed.
	// Otherwise mutants holds exactly the one FilterByStableID returned:
	// the filters only drop.
	if mr.cfg.RunMutantID != "" {
		if len(mr.mutants) == 0 {
			return nil, runMutantDroppedError(mr.cfg.RunMutantID, mr.cfg.ChangedSince, mr.suppressed)
		}
		mr.runTarget = &mr.mutants[0]
	}

	mr.pendingCount = 0
	notCoveredCount := 0
	for _, m := range mr.mutants {
		switch m.Status {
		case mutator.StatusPending:
			mr.pendingCount++
		case mutator.StatusNotCovered:
			notCoveredCount++
		}
	}
	if mr.opts.shard.Active() {
		mr.term.PhaseDone(fmt.Sprintf("%d found in shard %s of %d (%d not covered, %d to test)",
			len(mr.mutants), mr.opts.shard.String(), mr.totalDiscovered, notCoveredCount, mr.pendingCount))
	} else {
		mr.term.PhaseDone(fmt.Sprintf("%d found (%d not covered, %d to test)", len(mr.mutants), notCoveredCount, mr.pendingCount))
	}
	return found.Files, nil
}

// filterBySource applies the filters that need only the source and git:
// --changed-since, then directives, then --exclude-calls. dirSuppressed holds
// directive drops and callSuppressed holds --exclude-calls drops. Directive
// warnings go to warn.
func (mr *mutationRun) filterBySource(ctx context.Context, fset *token.FileSet, mutants []mutator.Mutant, files map[string]*discover.ParsedFile, warn io.Writer) (kept []mutator.Mutant, dirSuppressed, callSuppressed []discover.Suppression, err error) {
	kept = mutants
	if mr.cfg.ChangedSince != "" {
		gitRoot, ranges, gerr := mr.changedLines(ctx)
		if gerr != nil {
			return nil, nil, nil, gerr
		}
		kept = discover.FilterByDiff(kept, ranges, gitRoot)
	}
	kept, dirSuppressed = discover.FilterByDirectives(fset, kept, files, warn)
	// Directives run first so that where both could apply, the reason
	// surfaced under --verbose is the one a human wrote at the site.
	kept, callSuppressed = discover.FilterByCalls(fset, kept, files, mr.filters.callExcluder)
	return kept, dirSuppressed, callSuppressed, nil
}

// changedLines returns the repository root and the line ranges changed
// since --changed-since, asking git on the first call only.
func (mr *mutationRun) changedLines(ctx context.Context) (string, map[string][]discover.LineRange, error) {
	if mr.diffLoaded {
		return mr.diffRoot, mr.diffRanges, nil
	}
	root, err := gitRootFunc(ctx, mr.projectDir)
	if err != nil {
		return "", nil, fmt.Errorf("--changed-since requires a git repository: %w", err)
	}
	ranges, err := runGitDiffFunc(ctx, mr.projectDir, mr.cfg.ChangedSince)
	if err != nil {
		return "", nil, err
	}
	mr.diffLoaded, mr.diffRoot, mr.diffRanges = true, root, ranges
	return root, ranges, nil
}

// printDryRun lists the discovered mutants for --dry-run.
func (mr *mutationRun) printDryRun() {
	for _, m := range mr.mutants {
		fmt.Fprintf(stdout, "[%s] %s:%d:%d  %s → %s  (%s)\n",
			m.Status.String(), m.RelFile, m.Line, m.Col,
			m.Original, m.Replacement, m.Type)
	}
}

// preReadSources collects every production source file into memory once,
// for the overlays and for cache hashing. parsed is discoverMutants' parse
// cache: the bytes discovery parsed are reused, so the overlays patch
// exactly what the mutant offsets were computed on.
func (mr *mutationRun) preReadSources(parsed map[string]*discover.ParsedFile) error {
	var err error
	mr.srcCache, err = preReadFilesFunc(mr.pkgs, parsed)
	if err != nil {
		return fmt.Errorf("pre-reading source files: %w", err)
	}
	if mr.hasher != nil {
		// Hasher was created early (before PreReadFiles) for the
		// coverage-key calc; attach the in-memory source map now so
		// per-mutant Lookup's prodHash calls skip disk reads. It also
		// drops what the coverage-key calc memoized for production files
		// and hashes each package again: those hashes were read before
		// coverage and the baseline, and the cache entries must be keyed
		// on the inputs the mutants are measured on.
		mr.hasher.SetSrcCache(mr.srcCache)
	}
	return nil
}

// buildTestMap records which tests cover which lines, so each mutant runs
// only its covering tests. Failure is fatal only under -coverpkg.
func (mr *mutationRun) buildTestMap(ctx context.Context) error {
	if mr.pendingCount == 0 {
		return nil
	}
	var err error
	mr.term.Phase("Building per-test coverage map...")
	// testTimeout also bounds each test's solo coverage run: a test that
	// can't finish in the suite's ceiling would time out every mutant it
	// covers anyway, and a bare test binary has no timeout of its own.
	mr.testMap, err = buildTestMapFunc(ctx, mr.projectDir, mr.coveragePatterns, coverage.BuildOptions{
		CoverPkg:    mr.coverPkgEff,
		Tags:        mr.cfg.Tags,
		TmpDir:      mr.tmpDir,
		Workers:     mr.cfg.Workers,
		TestTimeout: mr.testTimeout,
		TestFlags:   coverageTestFlags(mr.cfg.TestFlagFields(), runner.ShortFlagFromEnv(), mr.cfg.TestCPU),
		Lines:       pendingLines(mr.mutants),
		GOROOT:      mr.goroot,
	})
	if err != nil {
		// An interrupt stops the run here, as in every other phase; it
		// isn't a map failure to work around.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// With -coverpkg the map fails only when it can't tell which
		// packages have tests (see coverage.BuildTestMap). Those are
		// the suites a mutant's verdict rests on beyond its own package's:
		// without them a mutant only an importer's tests kill reads LIVED.
		if mr.coverPkgEff != "" {
			return fmt.Errorf("per-test coverage map: %w", err)
		}
		// Non-fatal: fall back to running all tests per mutant.
		fmt.Fprintf(stderr, "warning: per-test coverage map failed: %v\n", err)
		mr.testMap = nil
		mr.term.PhaseDone("skipped (will run all tests per mutant)")
	} else {
		mr.term.PhaseDone("done")
		for _, w := range mr.testMap.Warnings() {
			fmt.Fprintf(stderr, "warning: per-test coverage map: %s\n", w)
		}
	}
	return nil
}

// applyCache replays prior verdicts for mutants whose package and covering
// tests are unchanged since the cached run.
func (mr *mutationRun) applyCache() {
	if mr.cfg.RunMutantID != "" {
		return
	}
	hits := mr.loadedCache.Lookup(mr.mutants, mr.hasher)
	if hits == 0 {
		return
	}
	mr.pendingCount -= hits
	// When equivalence detection is off this run, a cached EQUIVALENT
	// must not surface — report the survivor honestly as LIVED.
	if !mr.cfg.DetectEquivalent {
		demoteEquivalents(mr.mutants)
	}
	mr.term.Info("Cache: %d mutant outcomes reused from %s", hits, mr.cfg.Cache)
}

// demoteEquivalents reports every EQUIVALENT mutant as LIVED.
func demoteEquivalents(mutants []mutator.Mutant) {
	for i := range mutants {
		if mutants[i].Status == mutator.StatusEquivalent {
			mutants[i].Status = mutator.StatusLived
		}
	}
}

// runMutants tests every pending mutant, runs the opt-in equivalence pass
// over the survivors, and flushes the cache, checkpointing as it goes.
func (mr *mutationRun) runMutants(ctx context.Context) {
	mr.term.BeginProgress(mr.pendingCount)
	// Idle "(compiling)" heartbeat so the TTY doesn't sit silent during
	// the first per-package go-test compile (no OnResult until the first
	// mutant completes). First OnResult auto-stops it; the defer covers
	// the all-cached / zero-pending paths where OnResult never fires.
	mr.term.StartHeartbeat()
	defer mr.term.StopHeartbeat()

	// pool.Run mutates the slice in place.
	// TimeoutPolicy resolves per-mutant deadlines from the per-test
	// durations recorded on the testMap, falling back to the global
	// baseline×coefficient ceiling. testTimeout stays the absolute cap.
	policy := timeoutPolicyFor(&mr.cfg, mr.testTimeout)

	// Seed lastCheckpoint so the first periodic checkpoint fires one full
	// interval into the run, not on the very first mutant.
	mr.lastCheckpoint = time.Now()
	runPoolFunc(ctx, poolRunConfig{
		workers: mr.cfg.Workers,
		exec: runner.ExecOpts{
			TestCPU:   mr.cfg.TestCPU,
			Tags:      mr.cfg.Tags,
			TestFlags: mr.cfg.TestFlagFields(),
			GOROOT:    mr.goroot,
			MemoryCap: mr.filters.memCap,
			Short:     runner.ShortFlagFromEnv(),
		},
		policy:     policy,
		tmpDir:     mr.tmpDir,
		srcCache:   mr.srcCache,
		projectDir: mr.projectDir,
		testMap:    mr.testMap,
	}, mr.mutants, func(m mutator.Mutant) {
		mr.term.OnResult(m)
		mr.checkpoint(false)
	})
	// End the bar's line now, before the equivalence phase prints on it.
	// Stop the heartbeat first so its idle line can't repaint afterwards.
	mr.term.StopHeartbeat()
	mr.term.FinishProgress()

	// Trivial Compiler Equivalence pass (opt-in). Recompile each
	// surviving (LIVED) mutant with package-scoped `-gcflags=-S` and
	// reclassify it as EQUIVALENT when the assembly matches the original —
	// a compiler-proven non-gap. Verdicts are checkpointed as they land (the
	// throttled checkpoint callback, serialized with the workers' writes by
	// the detector), so a hard kill mid-pass keeps the equivalence work done
	// so far. Cached EQUIVALENT survivors stay EQUIVALENT and are skipped
	// (their Status is no longer LIVED).
	if mr.cfg.DetectEquivalent {
		mr.term.Phase("Detecting equivalent mutants...")
		equiv := runTCEFunc(ctx, tceRunConfig{
			projectDir: mr.projectDir,
			tags:       mr.cfg.Tags,
			srcCache:   mr.srcCache,
			workers:    mr.cfg.Workers,
			tmpDir:     mr.tmpDir,
		}, mr.mutants, func(mutator.Mutant) {
			mr.checkpoint(false)
		})
		mr.term.PhaseDone(fmt.Sprintf("%d equivalent", equiv))
	}

	// Final flush: attach the fresh coverage profile only here so mid-run
	// checkpoints don't re-marshal multi-MB coverage text every interval.
	// force=true bypasses the throttle and disable switch so --checkpoint-interval=0
	// still writes the cache once.
	if mr.loadedCache != nil && mr.coverageKey != "" && !mr.coverFromCache {
		mr.loadedCache.CoverageKey = mr.coverageKey
		mr.loadedCache.CoverageProfile = string(mr.profileBytes)
	}
	mr.profileBytes = nil
	mr.checkpoint(true)
}

// checkpoint flushes completed mutant outcomes to the cache file,
// throttled to cfg.CheckpointInterval. cache.Update only emits
// terminal-status mutants, so flushing a partially-complete slice
// mid-run is safe — pending mutants are simply omitted. No locking
// needed: pool.Run invokes onResult from a single goroutine, so the
// mutants-slice reads here are serialized with the collector's writes.
// Write failures are non-fatal — a stale cache only costs speed.
func (mr *mutationRun) checkpoint(force bool) {
	if mr.loadedCache == nil {
		return
	}
	if !force && mr.cfg.CheckpointInterval <= 0 {
		return
	}
	if !force && timeSinceFunc(mr.lastCheckpoint) < mr.cfg.CheckpointInterval {
		return
	}
	if mr.hasher != nil {
		mr.loadedCache.Update(mr.mutants, mr.hasher, mr.projectDir)
	}
	if err := cacheSaveFunc(mr.loadedCache, mr.cfg.Cache); err != nil {
		fmt.Fprintf(stderr, "warning: writing cache to %s: %v\n", mr.cfg.Cache, err)
		return // leave lastCheckpoint stale so the next onResult retries
	}
	mr.lastCheckpoint = time.Now()
}

// loadBaseline loads and validates the baseline file when --baseline is set.
// In check mode, a missing file fails immediately with exit 2; in update mode,
// a missing file enters bootstrap mode to create a new baseline at the end.
func (mr *mutationRun) loadBaseline() error {
	b, err := baselineLoadFunc(mr.cfg.Baseline, mr.goModule)
	if err == nil {
		mr.loadedBaseline = b
		mr.baselineExists = true
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		if mr.opts.baselineUpdate {
			return nil
		}
		return usageErrorf("baseline file %s not found (run with --baseline-update to create it)", mr.cfg.Baseline)
	}
	return usageError(err)
}

// evaluateBaseline compares completed mutant verdicts against the loaded
// baseline (or nil during initial bootstrap).
func (mr *mutationRun) evaluateBaseline() {
	partial := mr.cfg.ChangedSince != "" || mr.cfg.RunMutantID != "" || mr.opts.shard.Active()
	mr.baselineDiff = report.CompareBaseline(mr.loadedBaseline, mr.mutants, report.BaselineOptions{
		Path:          mr.cfg.Baseline,
		InScopeFiles:  mr.inScopeBaselineFiles(),
		EnabledTypes:  mr.enabledBaselineTypes(),
		SuppressedIDs: mr.suppressedStableIDs(),
		PartialScope:  partial,
		FileExists: func(relSlash string) bool {
			if mr.filters.excluder.Match(relSlash) {
				return false
			}
			_, err := os.Stat(filepath.Join(mr.projectDir, filepath.FromSlash(relSlash)))
			return err == nil
		},
	})
}

// enabledBaselineTypes returns the active MutationType names when --only or
// --disable narrows the run, or nil when the full mutator set is enabled.
func (mr *mutationRun) enabledBaselineTypes() map[string]bool {
	if len(mr.cfg.Only) == 0 && len(mr.cfg.Disable) == 0 {
		return nil
	}
	types := make(map[string]bool, len(mr.enabledMutators))
	for _, m := range mr.enabledMutators {
		types[string(m.Type())] = true
	}
	return types
}

// suppressedStableIDs returns the StableIDs of mutants dropped by directives
// or --exclude-calls so baseline comparison treats them as resolved rather
// than Phase-2 churn orphans.
func (mr *mutationRun) suppressedStableIDs() []string {
	ids := make([]string, len(mr.suppressed))
	for i, s := range mr.suppressed {
		ids[i] = s.Mutant.StableID
	}
	return ids
}

// inScopeBaselineFiles returns the set of module-relative slash paths for all
// production files in this run's resolved packages.
func (mr *mutationRun) inScopeBaselineFiles() map[string]bool {
	files := make(map[string]bool)
	for _, pkg := range mr.pkgs {
		for _, name := range pkg.GoFiles {
			abs := filepath.Join(pkg.Dir, name)
			files[relSlashPath(mr.projectDir, abs)] = true
		}
	}
	return files
}

func relSlashPath(root, absPath string) string {
	rel, err := filepath.Rel(root, absPath)
	if err != nil {
		return filepath.ToSlash(absPath)
	}
	return filepath.ToSlash(rel)
}

// shardScopeReport captures run-wide scope metadata stamped onto sharded
// JSON reports so `gomutants merge` can validate shard compatibility and
// evaluate `--baseline` / `--baseline-update` faithfully.
func (mr *mutationRun) shardScopeReport() *report.ShardScopeReport {
	inScope := slices.Collect(maps.Keys(mr.inScopeBaselineFiles()))
	slices.Sort(inScope)
	var enabled []string
	if types := mr.enabledBaselineTypes(); types != nil {
		enabled = slices.Collect(maps.Keys(types))
		slices.Sort(enabled)
	}
	return &report.ShardScopeReport{
		InScopeFiles:  inScope,
		ExcludedFiles: slices.Clone(mr.excludedFiles),
		EnabledTypes:  enabled,
		PartialScope:  mr.cfg.ChangedSince != "",
	}
}

// writeReports prints the summary and writes every requested report.
func (mr *mutationRun) writeReports() (*report.Report, error) {
	totalElapsed := time.Since(mr.coverStart)
	r := report.Generate(mr.mutants, mr.goModule, totalElapsed, len(mr.suppressed), len(mr.callSuppressed))
	r.ApplyBaseline(mr.baselineDiff)
	if mr.opts.shard.Active() {
		r.Shard = &report.ShardReport{Index: mr.opts.shard.Index, Total: mr.opts.shard.Total}
		if ids := mr.suppressedStableIDs(); len(ids) > 0 {
			r.SuppressedIDs = ids
		}
		r.ShardScope = mr.shardScopeReport()
	}
	mr.term.Summary(r)
	showHints := mr.showBaselineActionHints()
	if mr.baselineDiff != nil && showHints {
		mr.term.BaselineNewSurvivors(mr.baselineDiff.New, mr.cfg.Output)
	}
	// Under --run-mutant-id the command line already is the re-check, so
	// the hint would say nothing new. Under --baseline-update runs that
	// accept survivors (bootstrap, forced update, or churn-only refresh),
	// the user is updating the baseline rather than fixing regressions.
	if mr.cfg.RunMutantID == "" && (mr.baselineDiff == nil || showHints) {
		mr.term.RecheckHint(r)
	}

	if err := report.WriteJSON(r, mr.cfg.Output); err != nil {
		return nil, fmt.Errorf("writing report: %w", err)
	}
	mr.term.Info("Report: %s", mr.cfg.Output)

	if mr.opts.strykerOutput != "" || mr.opts.htmlOutput != "" {
		strykerData, err := report.EncodeStryker(mr.mutants, mr.projectDir, effectiveVersion())
		if err != nil {
			return nil, fmt.Errorf("encoding Stryker report: %w", err)
		}
		if mr.opts.strykerOutput != "" {
			if err := report.WriteStrykerBytes(mr.opts.strykerOutput, strykerData); err != nil {
				return nil, fmt.Errorf("writing Stryker report: %w", err)
			}
			mr.term.Info("Stryker report: %s", mr.opts.strykerOutput)
		}
		if mr.opts.htmlOutput != "" {
			if err := report.WriteHTMLBytes(mr.opts.htmlOutput, strykerData); err != nil {
				return nil, fmt.Errorf("writing HTML report: %w", err)
			}
			mr.term.Info("HTML report: %s", mr.opts.htmlOutput)
		}
	}

	if mr.opts.annotations == "github" {
		if err := report.WriteGitHubAnnotations(stdout, r); err != nil {
			return nil, fmt.Errorf("writing annotations: %w", err)
		}
	}
	return r, nil
}

// checkThresholds turns the finished report into run()'s exit status.
func (mr *mutationRun) checkThresholds(r *report.Report) error {
	// Threshold gates. Exit codes 10/11 match gremlins's surface so scripts
	// that distinguish the two failure modes keep working. Mutant coverage
	// uses the gremlins formula (KILLED+LIVED)/(KILLED+LIVED+NOT_COVERED);
	// r.MutationsCoverage in the JSON uses a different denominator and is
	// kept as-is for backward-compat with existing report consumers.
	//
	// We deviate from gremlins on two points: a gate is *skipped* (with a
	// stderr note) when its denominator is zero — empty discovery is almost
	// always a config issue, not a test-quality issue, and reporting "0.00%
	// below 80.00%" hides that. Error messages always include both
	// percentages so a single read shows the full state.
	// EQUIVALENT mutants are neither KILLED nor LIVED, so they fall out of
	// both gates' denominators here — a compiler-proven non-gap shouldn't
	// move efficacy or mutant coverage in either direction. INFRA ERROR
	// mutants fall out the same way, but unlike EQUIVALENT they represent a
	// *missing* measurement, so the run warns before evaluating the gates.
	warnInfraErrors(stderr, r)
	// --run-mutant-id exists to answer one question — "did the test I just
	// wrote kill this mutant?" — from an exit code. Every status other than
	// KILLED and LIVED leaves that unanswered, and the gates below would
	// still exit 0: those statuses drop out of the efficacy denominator,
	// and a zero denominator skips the gate entirely. Report the non-answer
	// rather than let a script read it as a kill.
	if mr.runTarget != nil {
		if s := mr.runTarget.Status; s != mutator.StatusKilled && s != mutator.StatusLived {
			return fmt.Errorf("--run-mutant-id %q produced no verdict: the mutant is %s", mr.cfg.RunMutantID, s)
		}
	}
	if err := mr.checkBaseline(r); err != nil {
		return err
	}
	return checkScoreThresholds(r, mr.opts.thresholdEfficacy, mr.opts.thresholdMcover)
}

func checkScoreThresholds(r *report.Report, thresholdEfficacy, thresholdMcover float64) error {
	tested := r.MutantsKilled + r.MutantsLived
	mcoverDenom := tested + r.MutantsNotCovered
	mcoverPct := func() float64 {
		return float64(tested) / float64(mcoverDenom) * 100
	}

	if thresholdEfficacy > 0 {
		if tested == 0 {
			fmt.Fprintln(stderr, "gomutants: no testable mutants discovered; --threshold-efficacy not evaluated")
		} else if r.TestEfficacy < thresholdEfficacy {
			return &exitError{
				code: exitCodeEfficacy,
				err:  fmt.Errorf("test efficacy %.2f%% below --threshold-efficacy=%.2f%% (mutant coverage: %.2f%%)", r.TestEfficacy, thresholdEfficacy, mcoverPct()),
			}
		}
	}
	if thresholdMcover > 0 {
		if mcoverDenom == 0 {
			fmt.Fprintln(stderr, "gomutants: no covered or testable mutants discovered; --threshold-mcover not evaluated")
		} else if mc := mcoverPct(); mc < thresholdMcover {
			return &exitError{
				code: exitCodeMutantCoverage,
				err:  fmt.Errorf("mutant coverage %.2f%% below --threshold-mcover=%.2f%% (test efficacy: %.2f%%)", mc, thresholdMcover, r.TestEfficacy),
			}
		}
	}
	return nil
}

// baselineGateState bundles the inputs shared by mutationRun and `gomutants merge`
// for baseline enforcement, ID-churn hints, and --baseline-update ratcheting.
type baselineGateState struct {
	path           string
	goModule       string
	loadedBaseline *report.Baseline
	baselineExists bool
	diff           *report.BaselineDiff
	update         bool
	force          bool
	term           *report.Terminal
}

func (g *baselineGateState) showActionHints() bool {
	if !g.baselineExists {
		return false
	}
	if !g.update {
		return true
	}
	return !g.force && g.diff.BlockingNewCount() > 0
}

func (g *baselineGateState) churnHint(cm report.BaselineChurnMatch) string {
	if !cm.AutoRefresh() {
		if g.force {
			return ""
		}
		return " (run with --baseline-update --baseline-force to accept)"
	}
	if g.update {
		return ""
	}
	return " (run with --baseline-update to refresh)"
}

func (g *baselineGateState) check(r *report.Report) error {
	if g.diff == nil {
		return nil
	}
	for _, cm := range g.diff.ChurnMatches {
		fmt.Fprintf(stderr, "gomutants: suspected baseline ID churn (%s): %s may correspond to %s%s\n",
			cm.Reason, cm.NewID, cm.OldID, g.churnHint(cm))
	}
	if g.update {
		return g.applyUpdate(r)
	}
	if len(g.diff.New) > 0 {
		return &exitError{
			code: exitCodeEfficacy,
			err: fmt.Errorf("%d new surviving mutant(s) not in baseline %s (baselined: %d, resolved: %d)",
				len(g.diff.New), g.path, len(g.diff.Matched), len(g.diff.Resolved)),
		}
	}
	if len(g.diff.Resolved) > 0 {
		g.term.Info("Baseline: %d survivor(s) resolved — run with --baseline-update to ratchet %s",
			len(g.diff.Resolved), g.path)
	}
	return nil
}

func (g *baselineGateState) applyUpdate(r *report.Report) error {
	if r.MutantsInfraError > 0 {
		return fmt.Errorf("refusing to update baseline %s: %d mutant(s) ended in INFRA ERROR — rerun once the host is healthy",
			g.path, r.MutantsInfraError)
	}
	blockingNew := g.diff.BlockingNewCount()
	if g.baselineExists && blockingNew > 0 && !g.force {
		return &exitError{
			code: exitCodeEfficacy,
			err: fmt.Errorf("refusing to update baseline %s: %d new surviving mutant(s) found (fix them or re-run with --baseline-force to accept)",
				g.path, blockingNew),
		}
	}
	acceptNew := !g.baselineExists || g.force
	updated := report.BuildUpdatedBaseline(g.goModule, g.diff, acceptNew)
	if g.baselineExists && report.BaselineEqual(g.loadedBaseline, updated) {
		g.term.Info("Baseline unchanged: %s (%d survivors)", g.path, len(updated.Entries))
		return nil
	}
	if err := baselineSaveFunc(updated, g.path); err != nil {
		return fmt.Errorf("writing baseline %s: %w", g.path, err)
	}
	switch {
	case !g.baselineExists:
		g.term.Info("Baseline created: %s (%d survivors)", g.path, len(updated.Entries))
	case blockingNew > 0:
		g.term.Info("Baseline updated (forced): %s (%d survivors, +%d added, -%d resolved, %d IDs refreshed)",
			g.path, len(updated.Entries), g.diff.UnmatchedNewCount(), len(g.diff.Resolved), len(g.diff.ChurnMatches))
	default:
		g.term.Info("Baseline updated: %s (%d survivors, -%d resolved, %d IDs refreshed)",
			g.path, len(updated.Entries), len(g.diff.Resolved), len(g.diff.ChurnMatches))
	}
	return nil
}

func (mr *mutationRun) baselineGate() *baselineGateState {
	return &baselineGateState{
		path:           mr.cfg.Baseline,
		goModule:       mr.goModule,
		loadedBaseline: mr.loadedBaseline,
		baselineExists: mr.baselineExists,
		diff:           mr.baselineDiff,
		update:         mr.opts.baselineUpdate,
		force:          mr.opts.baselineForce,
		term:           mr.term,
	}
}

// showBaselineActionHints reports whether baseline-mode runs should print the
// new-survivor list and re-check hint.
func (mr *mutationRun) showBaselineActionHints() bool {
	return mr.baselineGate().showActionHints()
}

// checkBaseline emits ID-churn warnings, performs --baseline-update ratcheting
// when requested, and enforces the baseline gate (exit 10 on new survivors).
func (mr *mutationRun) checkBaseline(r *report.Report) error {
	return mr.baselineGate().check(r)
}
