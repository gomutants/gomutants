package main

import (
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/gomutants/gomutants/internal/config"
	"github.com/gomutants/gomutants/internal/discover"
)

// cliOptions is the parsed command line. rawArgs (with any leading "unleash"
// stripped) is re-parsed directly onto the YAML-loaded config.Config in
// loadConfig so only flags actually passed on the CLI override config values;
// the remaining fields are CLI-only and never come from .gomutants.yml.
type cliOptions struct {
	rawArgs               []string
	configPath            string
	checkpointIntervalSet bool
	runOptions
	showVersion  bool
	listMutators bool
}

// runOptions are the CLI-only settings the mutation run itself reads.
type runOptions struct {
	// packages is the positional package patterns, defaulted to ./... .
	packages []string

	shard             discover.ShardSpec
	strykerOutput     string
	htmlOutput        string
	annotations       string
	thresholdEfficacy float64
	thresholdMcover   float64
	baselineUpdate    bool
	baselineForce     bool
}

// parseConfigFlags binds every CLI flag directly onto cfg and o and parses
// args. Passing cfg's existing values as defaults leaves unpassed flags
// untouched, so calling this once against config.Default() validates args and
// handles --help/--version/--list-mutators, and calling it again against the
// YAML-loaded config overlays only the flags passed on the command line.
func parseConfigFlags(args []string, cfg *config.Config, o *cliOptions, out io.Writer) error {
	fs := flag.NewFlagSet("gomutants", flag.ContinueOnError)
	fs.SetOutput(out)

	// --test-flags is repeatable; the values are joined once parsing ends.
	var testFlags []string
	csvFlag := func(name, usage string, dst *[]string) {
		fs.Func(name, usage, func(s string) error {
			*dst = splitAndTrim(s)
			return nil
		})
	}

	fs.IntVar(&cfg.Workers, "workers", cfg.Workers, "parallel workers (default: NumCPU)")
	fs.IntVar(&cfg.Workers, "w", cfg.Workers, "parallel workers (shorthand)")
	fs.IntVar(&cfg.TestCPU, "test-cpu", cfg.TestCPU, "value passed to inner go test -cpu per mutant (0 omits the flag; go test then uses GOMAXPROCS)")
	fs.IntVar(&cfg.TimeoutCoefficient, "timeout-coefficient", cfg.TimeoutCoefficient, fmt.Sprintf("multiply baseline test time for the global timeout ceiling (default: %d)", config.DefaultTimeoutCoefficient))
	fs.Float64Var(&cfg.TimeoutMargin, "timeout-margin", cfg.TimeoutMargin, fmt.Sprintf("scale per-test sums into the per-mutant adaptive timeout (default: %g)", config.DefaultTimeoutMargin))
	fs.DurationVar(&cfg.TimeoutMin, "timeout-min", cfg.TimeoutMin, fmt.Sprintf("floor for the per-mutant adaptive timeout (default: %s)", config.DefaultTimeoutMin))
	fs.BoolVar(&cfg.AdaptiveTimeout, "adaptive-timeout", cfg.AdaptiveTimeout, "use per-test durations to size each mutant's timeout (default: true; pass =false to disable)")
	fs.BoolVar(&cfg.DetectEquivalent, "detect-equivalent", cfg.DetectEquivalent, "after testing, compile each surviving mutant with -gcflags=-S and mark it EQUIVALENT when the generated assembly is identical to the original (Trivial Compiler Equivalence; default false, adds one package compile per survivor)")
	fs.Func("checkpoint-interval", fmt.Sprintf("how often to flush completed mutant outcomes to the cache mid-run so a hard kill (OOM, CI timeout, SIGKILL) loses at most this much progress; 0 disables (default: %s)", config.DefaultCheckpointInterval), func(s string) error {
		d, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("--checkpoint-interval: %v", err)
		}
		if d < 0 {
			return fmt.Errorf("--checkpoint-interval must be >= 0, got %s", d)
		}
		cfg.CheckpointInterval = d
		o.checkpointIntervalSet = true
		return nil
	})
	fs.StringVar(&cfg.CoverPkg, "coverpkg", cfg.CoverPkg, "coverage package pattern")
	// The back-quoted `size` is the value placeholder; see the
	// --test-flags comment below for why it must come first.
	fs.StringVar(&cfg.MemoryCap, "memory-cap", cfg.MemoryCap, "memory cap: a mutant's build or test run whose process group uses more than this `size` (MiB or GiB, from 64MiB to 1024GiB, e.g. 4GiB, 3072MiB) is killed — builds read INFRA ERROR, test runs read TIMED OUT (or INFRA ERROR if its tests need more than 4x it without any mutant); off disables it (default: 2GiB). A package whose tests go over it without any mutant gets up to 4x it for its test runs. The coverage, per-test coverage-map, baseline and --detect-equivalent runs aren't capped. No effect on Windows")
	fs.StringVar(&cfg.Tags, "tags", cfg.Tags, "comma-separated build tags forwarded as -tags to the inner go list/go test (gremlins-compat)")
	// fs.Func rather than StringVar so repeated --test-flags accumulate
	// instead of the last one silently winning; a user building the value
	// up across a wrapper script and a CI invocation expects both to apply.
	// The back-quoted `flags` is deliberate and must come first: flag's
	// UnquoteUsage takes the first back-quoted token as the value
	// placeholder shown in --help. Any other backticks in this string
	// would be consumed instead, printing e.g. "-test-flags go test".
	fs.Func("test-flags", "`flags` forwarded verbatim to the inner go test runs (per-mutant, coverage, baseline) and to nothing else; whitespace-separated, repeatable. Placed after the package argument; use -args within flags for test-binary names that collide with go test flags (see README). Use to trade mutation fidelity for speed on property-based suites, e.g. --test-flags=-short", func(s string) error {
		testFlags = append(testFlags, s)
		return nil
	})
	fs.StringVar(&cfg.Output, "output", cfg.Output, "JSON report path")
	fs.StringVar(&cfg.Output, "o", cfg.Output, "JSON report path (shorthand)")
	fs.StringVar(&o.configPath, "config", ".gomutants.yml", "config file path")
	csvFlag("disable", "comma-separated mutator types to disable", &cfg.Disable)
	csvFlag("only", "comma-separated mutator types to run (disables all others)", &cfg.Only)
	csvFlag("exclude-files", "comma-separated regexps; skip mutating production files whose module-relative path matches any (e.g. \"vendor/,_gen\\\\.go$\")", &cfg.ExcludeFiles)
	csvFlag("exclude-calls", "comma-separated selector globs; suppress mutants inside calls whose selector matches any (e.g. \"log.Print*,*.Debug\"). Extends the built-in stdlib-logging set", &cfg.ExcludeCalls)
	fs.BoolVar(&cfg.ExcludeCallsDefaults, "exclude-calls-defaults", cfg.ExcludeCallsDefaults, "apply the built-in --exclude-calls set for Go's standard-library logging (default: true; pass =false to narrow or replace it)")
	fs.StringVar(&cfg.ChangedSince, "changed-since", cfg.ChangedSince, "only test mutants on lines changed vs git ref (e.g. main, HEAD~1)")
	shardFlag := func(name, usage string) {
		fs.Func(name, usage, func(s string) error {
			spec, err := discover.ParseShardSpec(s)
			if err != nil {
				return err
			}
			o.shard = spec
			return nil
		})
	}
	shardFlag("shard", "run shard `INDEX/TOTAL` (1-based, e.g. 1/4) for parallel CI jobs; combine shard outputs with 'gomutants merge'")
	shardFlag("s", "run shard `INDEX/TOTAL` (shorthand)")
	// The back-quoted `id` is the value placeholder flag's UnquoteUsage
	// prints in --help; see the --test-flags comment above for why its
	// position within the string matters.
	fs.StringVar(&cfg.RunMutantID, "run-mutant-id", cfg.RunMutantID, "run only the mutant with this stable `id` (the id field of a JSON report entry; a unique prefix is accepted). Skips the incremental cache for that mutant so the verdict is always freshly measured")
	fs.StringVar(&cfg.Cache, "cache", cfg.Cache, "path to incremental-analysis cache file; skips mutants whose source package and covering tests are byte-identical to the cached run. Default .gomutants-cache.json. Pass --cache=off to disable")
	fs.StringVar(&cfg.Baseline, "baseline", cfg.Baseline, "path to committed baseline file of known surviving mutants; exit 10 only on new survivors absent from the baseline (empty disables)")
	fs.BoolVar(&o.baselineUpdate, "baseline-update", false, "create or shrink (ratchet) the --baseline file (also refreshes unambiguous same-declaration ID shifts); refuses new survivors and renamed functions unless --baseline-force is also passed")
	fs.BoolVar(&o.baselineForce, "baseline-force", false, "with --baseline-update, allow overwriting the baseline even when new surviving mutants exist")
	fs.StringVar(&o.annotations, "annotations", "", "emit annotations for surviving mutants (values: github)")
	fs.StringVar(&o.strykerOutput, "stryker-output", "", "also write a Stryker mutation-testing-elements report at this path (HTML viewer / dashboard)")
	fs.StringVar(&o.htmlOutput, "html-output", "", "also write a self-contained interactive HTML mutation report at this path (Stryker mutation-testing-elements viewer, no network deps)")
	fs.Float64Var(&o.thresholdEfficacy, "threshold-efficacy", 0, "minimum test efficacy %% (KILLED/(KILLED+LIVED)); exit 10 if not met. 0 disables (gremlins-compat)")
	fs.Float64Var(&o.thresholdMcover, "threshold-mcover", 0, "minimum mutant coverage %% ((KILLED+LIVED)/(KILLED+LIVED+NOT_COVERED)); exit 11 if not met. 0 disables (gremlins-compat)")
	fs.BoolVar(&cfg.DryRun, "dry-run", cfg.DryRun, "list mutants without testing")
	fs.BoolVar(&cfg.Verbose, "verbose", cfg.Verbose, "show each mutant as tested")
	fs.BoolVar(&cfg.Verbose, "v", cfg.Verbose, "verbose (shorthand)")
	fs.BoolVar(&cfg.Quiet, "quiet", cfg.Quiet, "suppress header, phase lines, and per-mutant progress; only the final summary prints (warnings still go to stderr)")
	fs.BoolVar(&cfg.Quiet, "q", cfg.Quiet, "quiet (shorthand)")
	fs.BoolVar(&cfg.Integration, "integration", cfg.Integration, "cross-package mode: route each mutant to covering tests in any package that imports it (widens coverage + the per-test build to the reverse-dependency closure). Manages -coverpkg itself; passing --coverpkg too is an error")
	fs.BoolVar(&o.showVersion, "version", false, "print version and exit")
	fs.BoolVar(&o.listMutators, "list-mutators", false, "print every mutator type with its description and example, then exit")

	if err := fs.Parse(args); err != nil {
		return err
	}
	if len(testFlags) > 0 {
		cfg.TestFlags = strings.Join(testFlags, " ")
	}
	o.packages = fs.Args()
	return nil
}

func splitAndTrim(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseFlags parses args into cliOptions and runs the checks that need
// nothing but the flags themselves. A parse failure, including -h, comes
// back as a usage error wrapping the flag package's error, so callers can
// detect flag.ErrHelp with errors.Is.
func parseFlags(args []string) (*cliOptions, error) {
	// Strip "unleash" for gremlins CLI compat.
	if len(args) > 0 && args[0] == "unleash" {
		args = args[1:]
	}

	o := &cliOptions{rawArgs: args}
	tmp := config.Default()
	if err := parseConfigFlags(args, &tmp, o, stderr); err != nil {
		return nil, usageError(err)
	}

	if tmp.TestCPU < 0 {
		return nil, usageErrorf("--test-cpu must be >= 0, got %d", tmp.TestCPU)
	}
	if tmp.Quiet && tmp.Verbose {
		return nil, usageErrorf("--quiet and --verbose cannot be used together")
	}

	switch o.annotations {
	case "", "github":
	default:
		return nil, usageErrorf("--annotations=%q not recognized (supported: github)", o.annotations)
	}

	if len(o.packages) == 0 {
		o.packages = []string{"./..."}
	}
	return o, nil
}

// runFilters are the user-supplied exclusion patterns, compiled once the
// config file and the flags have been merged, and the memory cap parsed
// then.
type runFilters struct {
	excluder     *discover.Excluder
	callExcluder *discover.CallExcluder
	// memCap is the memory cap in bytes, config.NoMemoryCap for off (see
	// config.MemoryCapBytes).
	memCap int64
}

// loadConfig merges the config file under the parsed flags and rejects
// combinations that are only invalid once both sources are known. Every
// failure here is a usage error: nothing has touched the project yet.
func loadConfig(opts *cliOptions) (config.Config, runFilters, error) {
	cfg, err := config.Load(opts.configPath)
	if err != nil {
		return config.Config{}, runFilters{}, usageError(err)
	}
	var overlay cliOptions
	if err := parseConfigFlags(opts.rawArgs, &cfg, &overlay, io.Discard); err != nil {
		return config.Config{}, runFilters{}, usageError(err)
	}
	cfg.ApplyDefaults()
	cfg.ResolveCache()

	if cfg.TestCPU < 0 {
		return config.Config{}, runFilters{}, usageErrorf("--test-cpu must be >= 0, got %d", cfg.TestCPU)
	}
	if cfg.Quiet && cfg.Verbose {
		return config.Config{}, runFilters{}, usageErrorf("--quiet and --verbose cannot be used together")
	}

	// Integration mode computes -coverpkg from the target packages so that
	// tests in importing packages record coverage on the mutated code. An
	// explicit --coverpkg would conflict with that computed value, so refuse
	// rather than silently pick one.
	if cfg.Integration && cfg.CoverPkg != "" {
		return config.Config{}, runFilters{}, usageErrorf("--integration manages -coverpkg automatically; do not also pass --coverpkg")
	}

	// --run-mutant-id exists to answer "did the test I just wrote kill this
	// mutant?" from an exit code, and --dry-run returns before anything is
	// compiled or tested. The pair would print the mutant and exit 0 — which
	// a script reads as a kill. Checked after merging because dry-run is
	// also a config-file key.
	if cfg.RunMutantID != "" && cfg.DryRun {
		return config.Config{}, runFilters{}, usageErrorf("--run-mutant-id cannot be used with --dry-run: a dry run tests nothing, so there is no verdict to report")
	}
	if opts.shard.Active() && cfg.RunMutantID != "" {
		return config.Config{}, runFilters{}, usageErrorf("--shard cannot be used with --run-mutant-id: a single-mutant run cannot be sharded")
	}

	if err := validateBaselineFlags(&cfg, opts); err != nil {
		return config.Config{}, runFilters{}, err
	}

	// Checked after merging so a value from .gomutants.yml is screened
	// too, not just the CLI one.
	if err := checkTestFlags(cfg.TestFlagFields()); err != nil {
		return config.Config{}, runFilters{}, usageError(err)
	}
	memCap, err := cfg.MemoryCapBytes()
	if err != nil {
		return config.Config{}, runFilters{}, usageError(err)
	}

	// Compile user-supplied patterns before any project or Go-tool work.
	// These are configuration errors even when the selected target also
	// happens to be unbuildable, so configuration must win that race.
	excluder, err := discover.NewExcluder(cfg.ExcludeFiles)
	if err != nil {
		return config.Config{}, runFilters{}, usageErrorf("--exclude-files: %w", err)
	}
	callExcluder, err := discover.NewCallExcluder(cfg.ResolvedExcludeCalls())
	if err != nil {
		return config.Config{}, runFilters{}, usageErrorf("--exclude-calls: %w", err)
	}

	// Periodic checkpointing rides on the cache file; with --cache=off
	// there is nothing to flush. Warn rather than silently ignore so a
	// user who set --checkpoint-interval isn't misled about durability.
	if cfg.Cache == "" && opts.checkpointIntervalSet {
		fmt.Fprintln(stderr, "gomutants: --checkpoint-interval ignored: --cache is off")
	}

	return cfg, runFilters{excluder: excluder, callExcluder: callExcluder, memCap: memCap}, nil
}

func validateBaselineFlags(cfg *config.Config, opts *cliOptions) error {
	if opts.baselineForce && !opts.baselineUpdate {
		return usageErrorf("--baseline-force requires --baseline-update")
	}
	if !opts.baselineUpdate {
		return nil
	}
	if cfg.Baseline == "" {
		return usageErrorf("--baseline-update requires --baseline <path> (or baseline in config)")
	}
	if cfg.DryRun {
		return usageErrorf("--baseline-update cannot be used with --dry-run: a dry run tests nothing")
	}
	if cfg.RunMutantID != "" {
		return usageErrorf("--baseline-update cannot be used with --run-mutant-id: a single-mutant run cannot rewrite the baseline")
	}
	if cfg.ChangedSince != "" {
		return usageErrorf("--baseline-update cannot be used with --changed-since: line-scoped runs cannot rewrite the baseline")
	}
	if opts.shard.Active() {
		return usageErrorf("--baseline-update cannot be used with --shard: a single shard cannot rewrite the baseline; pass --baseline-update to 'gomutants merge' instead")
	}
	return nil
}
