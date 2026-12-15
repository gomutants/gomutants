package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Workers            int `yaml:"workers"`
	TestCPU            int `yaml:"test-cpu"`
	TimeoutCoefficient int `yaml:"timeout-coefficient"`
	// TimeoutMargin scales per-mutant adaptive timeouts (sum of selected
	// per-test durations × this). Default 3.0 — wide enough to absorb GC
	// pauses, scheduler jitter, and mutated-code slowdowns without false
	// TIMED OUT classifications. Only used when AdaptiveTimeout is true.
	TimeoutMargin float64 `yaml:"timeout-margin"`
	// TimeoutMin floors the per-mutant adaptive timeout. Default 2s —
	// covers child-process fork + cold-start cost on tests that measure
	// in single-digit milliseconds. Only used when AdaptiveTimeout is true.
	TimeoutMin time.Duration `yaml:"timeout-min"`
	// AdaptiveTimeout enables per-mutant adaptive timeout selection.
	// Default true (set in Default).
	AdaptiveTimeout bool   `yaml:"adaptive-timeout"`
	CoverPkg        string `yaml:"coverpkg"`
	// Tags is forwarded verbatim as `-tags=<value>` to every inner `go`
	// command (list, test, test -c) so mutation testing reaches code
	// guarded by `//go:build` constraints. Go parses the comma-separated
	// list itself, so we pass the raw string through unchanged.
	Tags string `yaml:"tags"`
	// MemoryCap is the most memory a build or test run's process group
	// may use before it is killed: a whole number of MiB or GiB ("4GiB",
	// "3072MiB"), from 64MiB to 1024GiB, or "off". Empty is DefaultMemoryCap. A package whose
	// suite goes over it without any mutant still gets a raised cap for its
	// test runs, up to four times this. Use MemoryCapBytes in callers.
	MemoryCap string `yaml:"memory-cap"`
	// TestFlags is forwarded verbatim to the inner `go test` invocations
	// (per-mutant runs, the coverage run, the baseline run) and to nothing
	// else. Whitespace-separated; see TestFlagFields.
	TestFlags string   `yaml:"test-flags"`
	Output    string   `yaml:"output"`
	DryRun    bool     `yaml:"dry-run"`
	Verbose   bool     `yaml:"verbose"`
	Quiet     bool     `yaml:"quiet"`
	Disable   []string `yaml:"disable"`
	Only      []string `yaml:"only"`
	// ExcludeFiles holds regexps matched (unanchored) against each
	// production file's module-relative path; matching files are skipped
	// entirely, producing no mutants. Test files are never mutated and so
	// are unaffected.
	ExcludeFiles []string `yaml:"exclude-files"`
	// ExcludeCalls holds selector globs (`log.Print*`, `*.Debug`) matched
	// against the rendered selector of every call. Mutants inside a
	// matching call are suppressed — the Go analogue of PITest's
	// avoidCallsTo. Extends the built-in stdlib-logging set unless
	// ExcludeCallsDefaults is false; read via ResolvedExcludeCalls.
	ExcludeCalls []string `yaml:"exclude-calls"`
	// ExcludeCallsDefaults controls whether the built-in stdlib-logging
	// set is in effect. Default true (set in Default); set false to narrow
	// or replace the built-ins.
	ExcludeCallsDefaults bool   `yaml:"exclude-calls-defaults"`
	ChangedSince         string `yaml:"changed-since"`
	// RunMutantID narrows the run to the single mutant with this stable
	// id (the `id` field of a JSON report entry); a unique prefix is
	// accepted. Deliberately not YAML-backed so a committed config cannot
	// pin every later run to a single mutant; set from --run-mutant-id only.
	RunMutantID string `yaml:"-"`
	Cache       string `yaml:"cache"`
	// CheckpointInterval is how often completed mutant outcomes are
	// flushed to the cache file mid-run, so a hard kill (OOM, CI timeout,
	// SIGKILL) loses at most this much progress. 0 disables periodic
	// checkpointing — the cache is then written only once, at the end of
	// the run. Negative values revert to DefaultCheckpointInterval.
	CheckpointInterval time.Duration `yaml:"checkpoint-interval"`
	// DetectEquivalent enables the post-test Trivial Compiler Equivalence
	// pass that reclassifies provably-equivalent survivors as EQUIVALENT.
	// Default false (opt-in, adds one package compile per survivor).
	DetectEquivalent bool `yaml:"detect-equivalent"`
	// Integration enables cross-package per-test routing: a mutant is
	// routed to (and killed by) covering tests in any package that imports
	// it, not just tests in its own package. Off by default; see flags.go
	// for the -coverpkg conflict guard.
	Integration bool `yaml:"integration"`
	// Baseline is the path to a committed baseline file of known surviving
	// mutants (ratchet mode). Empty disables baseline checking. Update and
	// force flags are deliberately CLI-only so a committed config can never
	// silently rewrite the baseline.
	Baseline string `yaml:"baseline"`
}

// Built-in default values exposed as package-level constants so CLI flag
// descriptions can quote the same numbers.
const (
	DefaultTimeoutCoefficient = 10
	DefaultTimeoutMargin      = 3.0
	DefaultTimeoutMin         = 2 * time.Second
	// DefaultCheckpointInterval is the default cadence for mid-run cache
	// checkpointing. Cheap relative to per-mutant `go test` cost, and
	// bounds worst-case lost work on a hard kill to ~this duration.
	DefaultCheckpointInterval = 10 * time.Second
	DefaultOutput             = "mutation-report.json"
)

// DefaultMemoryCap is the memory cap, in bytes, a run gets when
// memory-cap is unset.
const DefaultMemoryCap int64 = 2 << 30

// NoMemoryCap is the memory cap, in bytes, of "off": no cap. It is
// negative so 0 stays free to mean unset in a zero value (see
// runner.ExecOpts).
const NoMemoryCap int64 = -1

// minMemoryCap and maxMemoryCap bound memory-cap. 64 MiB is below what
// any `go test -c` needs, so a cap under it is a slip of MiB for GiB,
// which would read every mutant TIMED OUT or INFRA ERROR and test none. 1
// TiB keeps a package's raised cap, up to four times it, from
// overflowing an int64.
const (
	minMemoryCap int64 = 64 << 20
	maxMemoryCap int64 = 1 << 40
)

// MemoryCapBytes returns the memory cap in bytes: DefaultMemoryCap when
// unset, NoMemoryCap for "off", or the parsed size. A size is a whole
// number, digits alone with no leading zero, followed by MiB or GiB in any
// case, from 64MiB to 1024GiB; the unit is required, so "4G" or a bare
// "4096" can't be read as a size it doesn't mean.
func (c *Config) MemoryCapBytes() (int64, error) {
	s := strings.TrimSpace(c.MemoryCap)
	if s == "" {
		return DefaultMemoryCap, nil
	}
	if strings.EqualFold(s, "off") {
		return NoMemoryCap, nil
	}
	var unit int64
	var unitName string
	switch suffix := s[len(s)-min(len(s), 3):]; {
	case strings.EqualFold(suffix, "MiB"):
		unit, unitName = 1<<20, "MiB"
	case strings.EqualFold(suffix, "GiB"):
		unit, unitName = 1<<30, "GiB"
	default:
		return 0, fmt.Errorf("memory-cap %q: want a size in MiB or GiB (e.g. 4GiB, 3072MiB) or off", c.MemoryCap)
	}
	digits := strings.TrimRight(s[:len(s)-3], " \t")
	if digits == "" || digits[0] == '0' || strings.TrimLeft(digits, "0123456789") != "" {
		return 0, fmt.Errorf("memory-cap %q: want a positive whole number of MiB or GiB (e.g. 4GiB, 3072MiB) or off", c.MemoryCap)
	}
	if len(digits) != len(s)-3 {
		return 0, fmt.Errorf("memory-cap %q: write it without a space, as %s%s", c.MemoryCap, digits, unitName)
	}
	// Digits alone fail to parse only out of an int's range, as the largest
	// int, which is over the bound too.
	parsed, _ := strconv.Atoi(digits)
	n := int64(parsed)
	if n > maxMemoryCap/unit {
		return 0, fmt.Errorf("memory-cap %q: must be at most 1024GiB", c.MemoryCap)
	}
	if n*unit < minMemoryCap {
		return 0, fmt.Errorf("memory-cap %q: must be at least 64MiB (did you mean %dGiB?)", c.MemoryCap, n)
	}
	return n * unit, nil
}

// defaultExcludeCalls is the built-in call-exclusion set: Go's standard
// library logging, and nothing else. Deliberately conservative, since it
// applies to every project with no opt-in.
//
// Three families are left out on purpose:
//   - log.Fatal*/log.Panic* — they exit or panic, so deleting one is a
//     real behavioural change a test can and should catch. Keeping them
//     mutable is what makes suppressing a whole call expression (rather
//     than only its argument list) safe.
//   - slog.New/SetDefault/With — logger construction and configuration,
//     not emission.
//   - Method-shaped globs like `*.Info` or `*.Error` — they would reach
//     err.Error() and any domain method that shares a name. A project
//     wanting them for its own logger adds them itself.
//
// Attribute constructors (slog.String, slog.Int, …) need no entry: they
// appear as arguments to a matching call, and so already sit inside its
// suppressed span.
var defaultExcludeCalls = []string{
	"log.Print*",
	"log.Output",
	"slog.Debug*",
	"slog.Info*",
	"slog.Warn*",
	"slog.Error*",
	"slog.Log*",
}

// ResolvedExcludeCalls is the call-exclusion list actually applied: the
// built-in set followed by the user's entries, or the user's entries
// alone when the built-ins are switched off. Centralized here so the CLI
// and any other caller can't disagree about what "extend" means.
func (c *Config) ResolvedExcludeCalls() []string {
	if !c.ExcludeCallsDefaults {
		return slices.Clone(c.ExcludeCalls)
	}
	return slices.Concat(defaultExcludeCalls, c.ExcludeCalls)
}

// TestFlagFields splits TestFlags into the argv fragments appended to each
// inner `go test`. Whitespace-separated, so a flag whose value contains a
// space cannot be expressed — repeat the flag or use its `=` form instead.
// Centralized here so every consumer (worker, coverage run, baseline run,
// cache key) splits identically; a per-call-site strings.Fields would let
// them drift.
func (c *Config) TestFlagFields() []string {
	return strings.Fields(c.TestFlags)
}

// CanonicalTestFlags is TestFlags reduced to the form cache identity is
// computed from: the split fields rejoined by single spaces. Whitespace
// can be normalized because it never reaches argv, but field order must be
// preserved. Arbitrary test-binary flags can be aliases for the same
// variable or otherwise interact while parsing, so even distinct names are
// not guaranteed to commute. Collapsing two orders onto one key could replay
// coverage and mutant verdicts from a behaviorally different run.
func (c *Config) CanonicalTestFlags() string {
	return strings.Join(c.TestFlagFields(), " ")
}

var numCPU = runtime.NumCPU

// DefaultWorkers returns the default worker count: NumCPU. Floored at 1.
// Use --workers / -w to override.
func DefaultWorkers() int {
	return max(1, numCPU())
}

func Default() Config {
	c := Config{
		AdaptiveTimeout:      true,
		CheckpointInterval:   DefaultCheckpointInterval,
		ExcludeCallsDefaults: true,
	}
	c.ApplyDefaults()
	return c
}

// ApplyDefaults replaces non-positive/empty fields with their built-in
// defaults. CheckpointInterval == 0 is valid (disables periodic
// checkpointing); only negative values revert to DefaultCheckpointInterval.
func (c *Config) ApplyDefaults() {
	if c.Workers <= 0 {
		c.Workers = DefaultWorkers()
	}
	if c.TimeoutCoefficient <= 0 {
		c.TimeoutCoefficient = DefaultTimeoutCoefficient
	}
	if c.TimeoutMargin <= 0 {
		c.TimeoutMargin = DefaultTimeoutMargin
	}
	if c.TimeoutMin <= 0 {
		c.TimeoutMin = DefaultTimeoutMin
	}
	if c.CheckpointInterval < 0 {
		c.CheckpointInterval = DefaultCheckpointInterval
	}
	if c.Output == "" {
		c.Output = DefaultOutput
	}
}

func Load(path string) (Config, error) {
	cfg := Default()

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return Config{}, fmt.Errorf("reading config %s: %w", path, err)
	}

	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("parsing config %s: %w", path, err)
	}

	cfg.ApplyDefaults()
	return cfg, nil
}

// ResolveCache materializes the cache path from the loaded config:
// "off" disables caching (Cache=""), an empty Cache enables it at the
// default path, and any other value passes through. Call after Load and
// CLI flag overlay so YAML and CLI inputs are merged before the default
// kicks in.
func (c *Config) ResolveCache() {
	switch c.Cache {
	case "off":
		c.Cache = ""
	case "":
		c.Cache = ".gomutants-cache.json"
	}
}
