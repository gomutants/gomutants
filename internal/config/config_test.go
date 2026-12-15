package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestDefaultWorkersFloor(t *testing.T) {
	orig := numCPU
	t.Cleanup(func() { numCPU = orig })

	for _, tc := range []struct {
		cpus, want int
	}{
		{0, 1},
		{1, 1},
		{4, 4},
	} {
		numCPU = func() int { return tc.cpus }
		if got := DefaultWorkers(); got != tc.want {
			t.Errorf("DefaultWorkers() with NumCPU=%d = %d, want %d", tc.cpus, got, tc.want)
		}
	}
}

func TestDefault(t *testing.T) {
	cfg := Default()
	if got, want := DefaultWorkers(), max(1, runtime.NumCPU()); got != want {
		t.Errorf("DefaultWorkers()=%d, want %d", got, want)
	}
	if cfg.Workers != DefaultWorkers() {
		t.Errorf("Workers=%d, want %d", cfg.Workers, DefaultWorkers())
	}
	if cfg.TimeoutCoefficient != 10 {
		t.Errorf("TimeoutCoefficient=%d, want 10", cfg.TimeoutCoefficient)
	}
	if cfg.TimeoutMargin != 3.0 {
		t.Errorf("TimeoutMargin=%v, want 3.0", cfg.TimeoutMargin)
	}
	if cfg.TimeoutMin != 2*time.Second {
		t.Errorf("TimeoutMin=%v, want 2s", cfg.TimeoutMin)
	}
	if !cfg.AdaptiveTimeout {
		t.Error("AdaptiveTimeout should default to true")
	}
	if cfg.DetectEquivalent {
		t.Error("DetectEquivalent should default to false")
	}
	if !cfg.ExcludeCallsDefaults {
		t.Error("ExcludeCallsDefaults should default to true")
	}
	if cfg.Output != "mutation-report.json" {
		t.Errorf("Output=%q, want %q", cfg.Output, "mutation-report.json")
	}
	if cfg.CheckpointInterval != DefaultCheckpointInterval {
		t.Errorf("CheckpointInterval=%v, want %v", cfg.CheckpointInterval, DefaultCheckpointInterval)
	}
}

func TestLoadMissing(t *testing.T) {
	cfg, err := Load("/nonexistent/.gomutants.yml")
	if err != nil {
		t.Fatalf("Load of missing file should not error: %v", err)
	}
	if cfg.Workers != DefaultWorkers() {
		t.Errorf("Workers=%d, want default %d", cfg.Workers, DefaultWorkers())
	}
}

func TestLoadValid(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".gomutants.yml")

	body := `workers: 4
test-cpu: 2
timeout-coefficient: 20
timeout-margin: 4.5
timeout-min: 5s
adaptive-timeout: false
detect-equivalent: true
integration: true
memory-cap: 4GiB
coverpkg: "./pkg/..."
tags: "integration,debug"
test-flags: "-rapid.checks=20 -short"
output: report.json
dry-run: true
verbose: true
quiet: true
disable:
  - BRANCH_IF
only:
  - ARITHMETIC_BASE
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	want := Default()
	want.Workers = 4
	want.TestCPU = 2
	want.TimeoutCoefficient = 20
	want.TimeoutMargin = 4.5
	want.TimeoutMin = 5 * time.Second
	want.AdaptiveTimeout = false
	want.DetectEquivalent = true
	want.Integration = true
	want.MemoryCap = "4GiB"
	want.CoverPkg = "./pkg/..."
	want.Tags = "integration,debug"
	want.TestFlags = "-rapid.checks=20 -short"
	want.Output = "report.json"
	want.DryRun = true
	want.Verbose = true
	want.Quiet = true
	want.Disable = []string{"BRANCH_IF"}
	want.Only = []string{"ARITHMETIC_BASE"}

	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("Load() =\n%+v\nwant:\n%+v", cfg, want)
	}
}

func TestLoadZeroValuesGetDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".gomutants.yml")
	// Explicitly set fields to zero — should fall back to defaults.
	body := "workers: 0\ntimeout-coefficient: 0\ntimeout-margin: 0\ntimeout-min: 0s\noutput: \"\"\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Workers != DefaultWorkers() {
		t.Errorf("Workers=%d, want default %d", cfg.Workers, DefaultWorkers())
	}
	if cfg.TimeoutCoefficient != DefaultTimeoutCoefficient {
		t.Errorf("TimeoutCoefficient=%d, want default %d", cfg.TimeoutCoefficient, DefaultTimeoutCoefficient)
	}
	if cfg.TimeoutMargin != DefaultTimeoutMargin {
		t.Errorf("TimeoutMargin=%v, want default %v", cfg.TimeoutMargin, DefaultTimeoutMargin)
	}
	if cfg.TimeoutMin != DefaultTimeoutMin {
		t.Errorf("TimeoutMin=%v, want default %v", cfg.TimeoutMin, DefaultTimeoutMin)
	}
	if cfg.Output != DefaultOutput {
		t.Errorf("Output=%q, want default %q", cfg.Output, DefaultOutput)
	}

	// Minimum valid positive values (1 / 1ns) must be preserved, not treated as zero.
	minCfg := Config{
		Workers:            1,
		TimeoutCoefficient: 1,
		TimeoutMargin:      1.0,
		TimeoutMin:         1,
		CheckpointInterval: -1,
		Output:             "x.json",
	}
	minCfg.ApplyDefaults()
	if minCfg.Workers != 1 || minCfg.TimeoutCoefficient != 1 ||
		minCfg.TimeoutMargin != 1.0 || minCfg.TimeoutMin != 1 {
		t.Errorf("ApplyDefaults overwrote minimum positive values: %+v", minCfg)
	}
	if minCfg.CheckpointInterval != DefaultCheckpointInterval {
		t.Errorf("CheckpointInterval=-1ns got %v, want default %v", minCfg.CheckpointInterval, DefaultCheckpointInterval)
	}
}

func TestLoadCheckpointInterval(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want time.Duration
	}{
		{"absent keeps default", "workers: 4\n", DefaultCheckpointInterval},
		{"explicit duration parses", "checkpoint-interval: 30s\n", 30 * time.Second},
		{"zero survives as disable", "checkpoint-interval: 0s\n", 0},
		{"negative reverts to default", "checkpoint-interval: -5s\n", DefaultCheckpointInterval},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, ".gomutants.yml")
			if err := os.WriteFile(path, []byte(tt.yaml), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.CheckpointInterval != tt.want {
				t.Errorf("CheckpointInterval=%v, want %v", cfg.CheckpointInterval, tt.want)
			}
		})
	}
}

func TestLoadReadError(t *testing.T) {
	// Use a directory path as config file — will cause a read error (not IsNotExist).
	dir := t.TempDir()
	_, err := Load(dir) // dir exists but is a directory, not a file.
	if err == nil {
		t.Fatal("expected error when reading a directory as config file")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("expected wrapped error, got %v", err)
	}
}

func TestLoadInvalidYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".gomutants.yml")
	if err := os.WriteFile(path, []byte("{{invalid"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := Load(path)
	if err == nil {
		t.Fatal("expected error for invalid YAML")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("expected wrapped error, got %v", err)
	}
}

func loadYAML(t *testing.T, body string) (Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".gomutants.yml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

// TestLoadUnknownFieldRejected is a regression test ensuring typos and unknown
// keys in .gomutants.yml fail loudly instead of silently falling back to
// defaults.
func TestLoadUnknownFieldRejected(t *testing.T) {
	cases := map[string]string{
		"typo for workers":                "worker: 4\n",
		"typo for memory-cap":             "mem-cap: 4GiB\n",
		"unknown key alongside valid key": "workers: 4\nunknown-option: true\n",
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := loadYAML(t, body)
			if err == nil {
				t.Fatalf("Load(%q) succeeded; want error for unknown config field", body)
			}
			if errors.Unwrap(err) == nil {
				t.Errorf("expected wrapped error, got %v", err)
			}
		})
	}
}

// TestLoadEmptyAndCommentsOnly ensures empty and comment-only config files
// remain valid and resolve to built-in defaults (guarding yaml.Decoder EOF
// handling when strict KnownFields decoding is enabled).
func TestLoadEmptyAndCommentsOnly(t *testing.T) {
	want := Default()
	for _, tc := range []struct {
		name string
		yaml string
	}{
		{"empty file", ""},
		{"comments only", "# gomutants config\n# nothing overridden yet\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := loadYAML(t, tc.yaml)
			if err != nil {
				t.Fatalf("Load(%s): %v", tc.name, err)
			}
			if !reflect.DeepEqual(cfg, want) {
				t.Errorf("Load(%s) = %+v, want default %+v", tc.name, cfg, want)
			}
		})
	}
}

// TestTestFlagFields pins the split contract every consumer depends on:
// the argv fragments appended to the inner `go test`. Unset must yield
// nothing appendable (not a one-element slice holding ""), which would
// otherwise reach `go test` as an empty argument and be read as a package
// pattern. Runs of whitespace collapse, and repeated --test-flags values
// (joined with a space by the CLI layer) come back in order.
func TestTestFlagFields(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"unset", "", nil},
		{"whitespace only", "   ", nil},
		{"single", "-short", []string{"-short"}},
		{"multiple", "-short -rapid.checks=20", []string{"-short", "-rapid.checks=20"}},
		{"collapses runs", "  -short   -race  ", []string{"-short", "-race"}},
		{"preserves order", "-a -b -c", []string{"-a", "-b", "-c"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{TestFlags: tc.in}
			got := cfg.TestFlagFields()
			if !slices.Equal(got, tc.want) {
				t.Errorf("TestFlagFields(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// TestCanonicalTestFlags pins the form cache identity is computed from.
// Whitespace never reaches the runner and can be normalized, but order is
// preserved because arbitrary test-binary flags may interact while they
// are parsed. The unset case must stay "" so a flag-less run matches a
// flag-less cache.
func TestCanonicalTestFlags(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"unset", "", ""},
		{"whitespace only", "   ", ""},
		{"already canonical", "-short", "-short"},
		{"leading and trailing space", "  -short  ", "-short"},
		{"collapses runs and preserves order", "-short    -race", "-short -race"},
		{"tabs and newlines", "-short\t-race\n-count=2", "-short -race -count=2"},
		{"detached value", "-gcflags  all=-N   -short", "-gcflags all=-N -short"},
		{"repeated flag keeps order", "-count=2 -count=1", "-count=2 -count=1"},
		{"repeated flag other order", "-count=1 -count=2", "-count=1 -count=2"},
		{"aliased repeat keeps order", "-short -test.short", "-short -test.short"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{TestFlags: tc.in}
			if got := cfg.CanonicalTestFlags(); got != tc.want {
				t.Errorf("CanonicalTestFlags(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	spaced := &Config{TestFlags: " -short   -race "}
	tight := &Config{TestFlags: "-short -race"}
	fewer := &Config{TestFlags: "-short"}
	if spaced.CanonicalTestFlags() != tight.CanonicalTestFlags() {
		t.Errorf("whitespace-only differences must canonicalize equal, got %q vs %q",
			spaced.CanonicalTestFlags(), tight.CanonicalTestFlags())
	}
	cheapThenFull := (&Config{TestFlags: "-cheap=20 -full=100"}).CanonicalTestFlags()
	fullThenCheap := (&Config{TestFlags: "-full=100 -cheap=20"}).CanonicalTestFlags()
	if cheapThenFull == fullThenCheap {
		t.Errorf("order-only differences must keep distinct cache identities, both gave %q", cheapThenFull)
	}
	lastWins := (&Config{TestFlags: "-count=1 -count=2"}).CanonicalTestFlags()
	firstWins := (&Config{TestFlags: "-count=2 -count=1"}).CanonicalTestFlags()
	if lastWins == firstWins {
		t.Errorf("repeated-flag orderings run differently and must not share a cache key, both gave %q", lastWins)
	}
	if spaced.CanonicalTestFlags() == fewer.CanonicalTestFlags() {
		t.Error("distinct flag sets must not canonicalize equal; the cache gate would stop discriminating")
	}
}

// TestDefaultTimeoutMinValue pins DefaultTimeoutMin against ARITHMETIC_BASE.
func TestDefaultTimeoutMinValue(t *testing.T) {
	if DefaultTimeoutMin != 2*time.Second {
		t.Errorf("DefaultTimeoutMin = %v, want 2s", DefaultTimeoutMin)
	}
}

// TestDefaultCheckpointIntervalValue pins DefaultCheckpointInterval against ARITHMETIC_BASE.
func TestDefaultCheckpointIntervalValue(t *testing.T) {
	if DefaultCheckpointInterval != 10*time.Second {
		t.Errorf("DefaultCheckpointInterval = %v, want 10s", DefaultCheckpointInterval)
	}
}

func TestResolveCache(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty resolves to default path", "", ".gomutants-cache.json"},
		{"off disables", "off", ""},
		{"explicit path passes through", "/tmp/x.json", "/tmp/x.json"},
		{"relative path passes through", ".cache.json", ".cache.json"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := Config{Cache: tc.in}
			c.ResolveCache()
			if c.Cache != tc.want {
				t.Errorf("Cache=%q, want %q", c.Cache, tc.want)
			}
		})
	}
}

// TestLoadExampleFile asserts the in-repo .gomutants.yml.example matches
// the Config struct field-for-field.
func TestLoadExampleFile(t *testing.T) {
	path := filepath.Join("..", "..", ".gomutants.yml.example")

	if _, err := Load(path); err != nil {
		t.Fatalf("Load(%s): %v", path, err)
	}

	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = f.Close() }()

	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	var cfg Config
	if err := dec.Decode(&cfg); err != nil {
		t.Fatalf("strict decode of %s failed — example contains keys absent from Config: %v", path, err)
	}
}

func TestResolvedExcludeCallsContents(t *testing.T) {
	cfg := Default()
	got := cfg.ResolvedExcludeCalls()
	for _, want := range []string{"log.Print*", "slog.Info*"} {
		if !slices.Contains(got, want) {
			t.Errorf("built-in set %v missing %q", got, want)
		}
	}
	for _, unwanted := range []string{"log.Fatal*", "log.Panic*", "*.Info", "*.Error"} {
		if slices.Contains(got, unwanted) {
			t.Errorf("built-in set must not contain %q (it is not unkillable-by-nature)", unwanted)
		}
	}
}

func TestResolvedExcludeCallsExtendsDefaults(t *testing.T) {
	cfg := Default()
	cfg.ExcludeCalls = []string{"*.Debug", "mylog.*"}
	got := cfg.ResolvedExcludeCalls()

	want := slices.Concat(defaultExcludeCalls, []string{"*.Debug", "mylog.*"})
	if !slices.Equal(got, want) {
		t.Errorf("ResolvedExcludeCalls() = %v, want %v (built-ins first, then user entries)", got, want)
	}
}

func TestResolvedExcludeCallsReplacesWhenDefaultsOff(t *testing.T) {
	cfg := Config{ExcludeCalls: []string{"mylog.*"}, ExcludeCallsDefaults: false}
	got := cfg.ResolvedExcludeCalls()

	if !slices.Equal(got, []string{"mylog.*"}) {
		t.Errorf("ResolvedExcludeCalls() = %v, want only the user entries", got)
	}
}

func TestResolvedExcludeCallsEmptyCases(t *testing.T) {
	cfg := Default()
	if got := cfg.ResolvedExcludeCalls(); !slices.Equal(got, defaultExcludeCalls) {
		t.Errorf("default config resolved to %v, want the built-in set", got)
	}
	if got := (&Config{ExcludeCallsDefaults: false}).ResolvedExcludeCalls(); len(got) != 0 {
		t.Errorf("defaults off with no user entries resolved to %v, want empty", got)
	}
}

func TestResolvedExcludeCallsDoesNotAlias(t *testing.T) {
	cfg := Default()
	cfg.ExcludeCalls = []string{"mylog.*"}
	first := cfg.ResolvedExcludeCalls()
	firstCopy := slices.Clone(first)

	second := cfg.ResolvedExcludeCalls()
	second[0] = "rewritten-builtin"
	second[len(second)-1] = "rewritten-user"

	if !slices.Equal(first, firstCopy) {
		t.Errorf("second resolve mutated the first result: %v, want %v", first, firstCopy)
	}
	if cfg.ExcludeCalls[0] != "mylog.*" {
		t.Errorf("resolve wrote through to Config.ExcludeCalls: %v", cfg.ExcludeCalls)
	}
	def := Default()
	if third := def.ResolvedExcludeCalls(); third[0] != defaultExcludeCalls[0] {
		t.Errorf("resolve mutated built-in set: %v", third)
	}
}

func TestLoadExcludeCalls(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".gomutants.yml")
	body := `exclude-calls:
  - "*.Debug"
  - "zap.*"
exclude-calls-defaults: false
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !slices.Equal(cfg.ExcludeCalls, []string{"*.Debug", "zap.*"}) {
		t.Errorf("ExcludeCalls=%v, want [*.Debug zap.*]", cfg.ExcludeCalls)
	}
	if cfg.ExcludeCallsDefaults {
		t.Error("exclude-calls-defaults: false must disable the built-ins")
	}
	if !slices.Equal(cfg.ResolvedExcludeCalls(), []string{"*.Debug", "zap.*"}) {
		t.Errorf("ResolvedExcludeCalls()=%v, want the user list alone", cfg.ResolvedExcludeCalls())
	}
}

func TestLoadWithoutExcludeCallsKeepsDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".gomutants.yml")
	if err := os.WriteFile(path, []byte("workers: 4\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.ExcludeCalls != nil {
		t.Errorf("ExcludeCalls=%v, want nil", cfg.ExcludeCalls)
	}
	if !slices.Equal(cfg.ResolvedExcludeCalls(), defaultExcludeCalls) {
		t.Errorf("ResolvedExcludeCalls()=%v, want the built-in set", cfg.ResolvedExcludeCalls())
	}
}

func TestLoadRejectsRunMutantID(t *testing.T) {
	cfg, err := loadYAML(t, "run-mutant-id: \"a.go:F:ARITHMETIC_BASE#1\"\n")
	if err == nil {
		t.Fatalf("Load succeeded with RunMutantID=%q; want error because run-mutant-id is CLI-only", cfg.RunMutantID)
	}
	if cfg.RunMutantID != "" {
		t.Errorf("RunMutantID=%q, want empty", cfg.RunMutantID)
	}
}

func TestMemoryCapBytes(t *testing.T) {
	const (
		unit  = "want a size in MiB or GiB"
		whole = "want a positive whole number"
		most  = "must be at most 1024GiB"
	)
	tests := []struct {
		in      string
		want    int64
		wantErr string // "" for none
	}{
		{"", DefaultMemoryCap, ""},
		{"  ", DefaultMemoryCap, ""},
		{"off", NoMemoryCap, ""},
		{"OFF", NoMemoryCap, ""},
		{"64MiB", 64 << 20, ""},
		{"3072MiB", 3072 << 20, ""},
		{"4GiB", 4 << 30, ""},
		{" 4GiB ", 4 << 30, ""},
		{"4gib", 4 << 30, ""},
		{"4GIB", 4 << 30, ""},
		{"3072mib", 3072 << 20, ""},
		{"1GiB", 1 << 30, ""},
		{"1024GiB", 1 << 40, ""},
		{"1048576MiB", 1 << 40, ""},
		{"1025GiB", 0, most},
		{"1048577MiB", 0, most},
		{"9223372036854775807MiB", 0, most},
		{"9223372036854775808MiB", 0, most},
		{"2MiB", 0, "must be at least 64MiB (did you mean 2GiB?)"},
		{"63MiB", 0, "must be at least 64MiB (did you mean 63GiB?)"},
		{"4 GiB", 0, "write it without a space, as 4GiB"},
		{"3072\tmib", 0, "write it without a space, as 3072MiB"},
		{"x GiB", 0, whole},
		{"4096", 0, unit},
		{"4G", 0, unit},
		{"4GB", 0, unit},
		{"iB", 0, unit},
		{"nope", 0, unit},
		{"GiB", 0, whole},
		{"0GiB", 0, whole},
		{"04GiB", 0, whole},
		{"-1GiB", 0, whole},
		{"+4GiB", 0, whole},
		{"1.5GiB", 0, whole},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			c := Config{MemoryCap: tt.in}
			got, err := c.MemoryCapBytes()
			if got != tt.want {
				t.Errorf("MemoryCapBytes(%q)=%d, want %d", tt.in, got, tt.want)
			}
			switch {
			case tt.wantErr == "" && err != nil:
				t.Errorf("MemoryCapBytes(%q) err=%v, want none", tt.in, err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr) || !strings.Contains(err.Error(), "memory-cap")):
				t.Errorf("MemoryCapBytes(%q) err=%v, want one naming memory-cap that says %q", tt.in, err, tt.wantErr)
			}
		})
	}
}

func TestDefaultMemoryCapValue(t *testing.T) {
	if DefaultMemoryCap != 2*1024*1024*1024 {
		t.Errorf("DefaultMemoryCap=%d, want 2 GiB", DefaultMemoryCap)
	}
	if NoMemoryCap != -1 {
		t.Errorf("NoMemoryCap=%d, want -1", NoMemoryCap)
	}
}

func TestLoadBaselineFieldAndRejectUpdateInYAML(t *testing.T) {
	cfg, err := loadYAML(t, "baseline: .gomutants-baseline.json\n")
	if err != nil {
		t.Fatalf("Load baseline: %v", err)
	}
	if cfg.Baseline != ".gomutants-baseline.json" {
		t.Errorf("Baseline = %q, want .gomutants-baseline.json", cfg.Baseline)
	}
	// baseline-update and baseline-force are CLI-only and must be rejected in YAML.
	for _, key := range []string{"baseline-update: true\n", "baseline-force: true\n"} {
		if _, err := loadYAML(t, key); err == nil {
			t.Errorf("expected error for CLI-only YAML key %q", key)
		}
	}
}
