package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp/syntax"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gomutants/gomutants/internal/config"
)

func TestParseConfigFlagsDefaultsAndLongBindings(t *testing.T) {
	cfg := config.Default()
	var o cliOptions
	var out bytes.Buffer
	if err := parseConfigFlags(nil, &cfg, &o, &out); err != nil {
		t.Fatalf("empty args: %v", err)
	}
	if o.thresholdEfficacy != 0 || o.thresholdMcover != 0 {
		t.Errorf("default thresholds = (%v, %v), want (0, 0)", o.thresholdEfficacy, o.thresholdMcover)
	}
	if o.checkpointIntervalSet {
		t.Error("checkpointIntervalSet should be false when unset")
	}

	args := []string{
		"--workers=3",
		"--test-cpu=2",
		"--timeout-coefficient=5",
		"--timeout-margin=2.5",
		"--timeout-min=4s",
		"--adaptive-timeout=false",
		"--detect-equivalent=true",
		"--checkpoint-interval=0s",
		"--coverpkg=./...",
		"--memory-cap=512MiB",
		"--tags=integration",
		"--test-flags=-short",
		"--test-flags=-race",
		"--output=out.json",
		"--config=custom.yml",
		"--disable=BRANCH_IF, RETURN_ZERO",
		"--only=ARITHMETIC_BASE",
		"--exclude-files=vendor/ , _gen\\.go$",
		"--exclude-calls=log.Print*,*.Debug",
		"--exclude-calls-defaults=false",
		"--changed-since=main",
		"--run-mutant-id=a.go:F:BRANCH_IF#1",
		"--cache=my.cache",
		"--baseline=my-baseline.json",
		"--baseline-update=true",
		"--baseline-force=true",
		"--annotations=github",
		"--stryker-output=stryker.json",
		"--html-output=report.html",
		"--threshold-efficacy=85.5",
		"--threshold-mcover=90.5",
		"--dry-run=true",
		"--verbose=true",
		"--quiet=true",
		"--integration=true",
		"--version=true",
		"--list-mutators=true",
		"./pkg/a",
	}
	cfg = config.Default()
	o = cliOptions{}
	if err := parseConfigFlags(args, &cfg, &o, &out); err != nil {
		t.Fatalf("all long flags: %v", err)
	}
	if cfg.Workers != 3 || cfg.TestCPU != 2 || cfg.TimeoutCoefficient != 5 ||
		cfg.TimeoutMargin != 2.5 || cfg.TimeoutMin != 4*time.Second ||
		cfg.AdaptiveTimeout || !cfg.DetectEquivalent || cfg.CheckpointInterval != 0 ||
		!o.checkpointIntervalSet || cfg.CoverPkg != "./..." || cfg.MemoryCap != "512MiB" ||
		cfg.Tags != "integration" || cfg.TestFlags != "-short -race" ||
		cfg.Output != "out.json" || o.configPath != "custom.yml" ||
		!slices.Equal(cfg.Disable, []string{"BRANCH_IF", "RETURN_ZERO"}) ||
		!slices.Equal(cfg.Only, []string{"ARITHMETIC_BASE"}) ||
		!slices.Equal(cfg.ExcludeFiles, []string{"vendor/", `_gen\.go$`}) ||
		!slices.Equal(cfg.ExcludeCalls, []string{"log.Print*", "*.Debug"}) ||
		cfg.ExcludeCallsDefaults || cfg.ChangedSince != "main" ||
		cfg.RunMutantID != "a.go:F:BRANCH_IF#1" || cfg.Cache != "my.cache" ||
		cfg.Baseline != "my-baseline.json" || !o.baselineUpdate || !o.baselineForce ||
		o.annotations != "github" || o.strykerOutput != "stryker.json" ||
		o.htmlOutput != "report.html" || o.thresholdEfficacy != 85.5 ||
		o.thresholdMcover != 90.5 || !cfg.DryRun || !cfg.Verbose || !cfg.Quiet ||
		!cfg.Integration || !o.showVersion || !o.listMutators ||
		!slices.Equal(o.packages, []string{"./pkg/a"}) {
		t.Errorf("parsed mismatch: cfg=%+v o=%+v", cfg, o)
	}
}

func TestParseConfigFlagsSingleAndShorthand(t *testing.T) {
	cfg := config.Default()
	var o cliOptions
	if err := parseConfigFlags([]string{"--test-flags=-short"}, &cfg, &o, &bytes.Buffer{}); err != nil {
		t.Fatalf("single test-flags: %v", err)
	}
	if cfg.TestFlags != "-short" {
		t.Errorf("TestFlags = %q, want %q", cfg.TestFlags, "-short")
	}

	cfg = config.Default()
	o = cliOptions{}
	if err := parseConfigFlags([]string{"-w=4", "-o=short.json", "-v", "-q"}, &cfg, &o, &bytes.Buffer{}); err != nil {
		t.Fatalf("shorthands: %v", err)
	}
	if cfg.Workers != 4 || cfg.Output != "short.json" || !cfg.Verbose || !cfg.Quiet {
		t.Errorf("shorthands mismatch: cfg=%+v", cfg)
	}
}

func TestParseConfigFlagsErrorsAndCheckpointValidation(t *testing.T) {
	cfg := config.Default()
	var o cliOptions
	var out bytes.Buffer
	if err := parseConfigFlags([]string{"--no-such-flag"}, &cfg, &o, &out); err == nil {
		t.Fatal("expected error for unknown flag")
	}
	if out.Len() == 0 {
		t.Error("expected flag error output to be written to out")
	}

	err := parseConfigFlags([]string{"--checkpoint-interval=notaduration"}, &cfg, &o, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "--checkpoint-interval:") {
		t.Fatalf("bad duration err = %v", err)
	}

	err = parseConfigFlags([]string{"--checkpoint-interval=-1ns"}, &cfg, &o, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "must be >= 0") {
		t.Errorf("negative duration err = %v, want >= 0 error", err)
	}
}

func TestParseFlagsUnleashAndValidation(t *testing.T) {
	o, err := parseFlags([]string{"unleash"})
	if err != nil {
		t.Fatalf("parseFlags(unleash): %v", err)
	}
	if !slices.Equal(o.packages, []string{"./..."}) || len(o.rawArgs) != 0 {
		t.Errorf("got packages=%v rawArgs=%v", o.packages, o.rawArgs)
	}

	if _, err := parseFlags([]string{"--test-cpu=-1"}); err == nil {
		t.Error("expected error for --test-cpu=-1")
	}
	if _, err := parseFlags([]string{"--test-cpu=0"}); err != nil {
		t.Errorf("--test-cpu=0 should be valid: %v", err)
	}
	if _, err := parseFlags([]string{"--quiet", "--verbose"}); err == nil {
		t.Error("expected error for --quiet --verbose")
	}
	if _, err := parseFlags([]string{"--quiet"}); err != nil {
		t.Errorf("--quiet alone should be valid: %v", err)
	}
	if _, err := parseFlags([]string{"--annotations=bogus"}); err == nil {
		t.Error("expected error for --annotations=bogus")
	}
}

func TestLoadConfigFileErrorsAndDefaults(t *testing.T) {
	badYAML := filepath.Join(t.TempDir(), "bad.yml")
	if err := os.WriteFile(badYAML, []byte(":\n\t:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadConfig(&cliOptions{configPath: badYAML}); err == nil {
		t.Error("expected error for malformed YAML config")
	}
	_, _, err := loadConfig(&cliOptions{
		configPath: filepath.Join(t.TempDir(), "missing.yml"),
		rawArgs:    []string{"--no-such-flag"},
	})
	if err == nil {
		t.Error("expected error for invalid rawArgs in loadConfig")
	}

	cfgPath := filepath.Join(t.TempDir(), "gm.yml")
	if err := os.WriteFile(cfgPath, []byte("cache: off\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// --workers=0 overrides YAML to 0 so loadConfig's post-overlay ApplyDefaults is load-bearing.
	opts, err := parseFlags([]string{"--config", cfgPath, "--workers=0"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := loadConfig(opts)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Workers <= 0 || cfg.Output == "" {
		t.Errorf("ApplyDefaults did not populate defaults: %+v", cfg)
	}
	if cfg.Cache != "" {
		t.Errorf("ResolveCache did not clear cache=off: %q", cfg.Cache)
	}
}

func TestLoadConfigValidationGates(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "none.yml")
	for _, okArgs := range [][]string{
		{"--config", missing, "--quiet"},
		{"--config", missing, "--verbose"},
		{"--config", missing, "--coverpkg=./..."},
		{"--config", missing, "--dry-run"},
		{"--config", missing, "--run-mutant-id=a.go:F:BRANCH_IF#1"},
	} {
		opts, err := parseFlags(okArgs)
		if err != nil {
			t.Fatalf("parseFlags(%v): %v", okArgs, err)
		}
		if _, _, err := loadConfig(opts); err != nil {
			t.Errorf("loadConfig(%v) unexpected error: %v", okArgs, err)
		}
	}
	for _, badArgs := range [][]string{
		{"--config", missing, "--run-mutant-id=a.go:F:BRANCH_IF#1", "--dry-run"},
		{"--config", missing, "--test-flags=-run=TestFoo"},
		{"--config", missing, "--memory-cap=1MiB"},
	} {
		opts, err := parseFlags(badArgs)
		if err != nil {
			t.Fatalf("parseFlags(%v): %v", badArgs, err)
		}
		if _, _, err := loadConfig(opts); err == nil {
			t.Errorf("loadConfig(%v): expected error, got nil", badArgs)
		}
	}
}

func TestLoadConfigYAMLValidationAndErrorWrapping(t *testing.T) {
	dir := t.TempDir()
	negCPU := filepath.Join(dir, "negcpu.yml")
	if err := os.WriteFile(negCPU, []byte("test-cpu: -1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts, err := parseFlags([]string{"--config", negCPU})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadConfig(opts); err == nil || !strings.Contains(err.Error(), "--test-cpu") {
		t.Errorf("YAML test-cpu=-1 err = %v", err)
	}

	qv := filepath.Join(dir, "quiet.yml")
	if err := os.WriteFile(qv, []byte("quiet: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts, err = parseFlags([]string{"--config", qv, "--verbose"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadConfig(opts); err == nil || !strings.Contains(err.Error(), "--quiet and --verbose") {
		t.Errorf("YAML quiet + CLI verbose err = %v", err)
	}

	opts, err = parseFlags([]string{"--config", filepath.Join(dir, "none.yml"), "--exclude-files=["})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = loadConfig(opts)
	var synErr *syntax.Error
	if !errors.As(err, &synErr) {
		t.Errorf("exclude-files err should wrap *syntax.Error, got %v", err)
	}

	opts, err = parseFlags([]string{"--config", filepath.Join(dir, "none.yml"), "--exclude-calls=*"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = loadConfig(opts)
	// Unwrap exitError -> fmt.Errorf("--exclude-calls: %w", err) -> NewCallExcluder err.
	if err == nil || errors.Unwrap(errors.Unwrap(err)) == nil {
		t.Errorf("exclude-calls err should wrap inner error, got %v", err)
	}
}

func TestLoadConfigCheckpointIntervalWarning(t *testing.T) {
	origStderr := stderr
	t.Cleanup(func() { stderr = origStderr })
	var errBuf bytes.Buffer
	stderr = &errBuf

	missing := filepath.Join(t.TempDir(), "none.yml")

	// Both cache=off and checkpoint-interval set -> warns.
	opts, err := parseFlags([]string{"--config", missing, "--cache=off", "--checkpoint-interval=1s"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadConfig(opts); err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if !strings.Contains(errBuf.String(), "--checkpoint-interval ignored") {
		t.Errorf("expected warning when cache=off and checkpoint-interval set, got %q", errBuf.String())
	}

	// cache=off without checkpoint-interval -> no warning.
	errBuf.Reset()
	opts, err = parseFlags([]string{"--config", missing, "--cache=off"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadConfig(opts); err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if errBuf.Len() != 0 {
		t.Errorf("unexpected warning when checkpoint-interval unset: %q", errBuf.String())
	}

	// cache enabled with checkpoint-interval set -> no warning.
	errBuf.Reset()
	opts, err = parseFlags([]string{"--config", missing, "--cache=keep.json", "--checkpoint-interval=1s"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadConfig(opts); err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if errBuf.Len() != 0 {
		t.Errorf("unexpected warning when cache is on: %q", errBuf.String())
	}
}

func TestLoadConfigBaselineValidationAndOverride(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "none.yml")

	// CLI --baseline="" disables a YAML-configured baseline.
	yml := filepath.Join(dir, "cfg.yml")
	if err := os.WriteFile(yml, []byte("baseline: .gomutants-baseline.json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts, err := parseFlags([]string{"--config", yml, "--baseline="})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := loadConfig(opts)
	if err != nil {
		t.Fatalf("loadConfig override empty: %v", err)
	}
	if cfg.Baseline != "" {
		t.Errorf("Baseline = %q, want empty after CLI --baseline=", cfg.Baseline)
	}

	// YAML baseline satisfies --baseline-update (and --baseline-force) requirement.
	opts, err = parseFlags([]string{"--config", yml, "--baseline-update", "--baseline-force"})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err = loadConfig(opts)
	if err != nil {
		t.Fatalf("loadConfig YAML baseline + --baseline-update --baseline-force: %v", err)
	}
	if cfg.Baseline != ".gomutants-baseline.json" {
		t.Errorf("Baseline = %q, want .gomutants-baseline.json", cfg.Baseline)
	}

	// Invalid flag combinations all fail with exitCodeUsageError (2).
	invalid := []struct {
		name    string
		args    []string
		wantSub string
	}{
		{
			name:    "force without update",
			args:    []string{"--config", missing, "--baseline=b.json", "--baseline-force"},
			wantSub: "--baseline-force requires --baseline-update",
		},
		{
			name:    "update without baseline",
			args:    []string{"--config", missing, "--baseline-update"},
			wantSub: "--baseline-update requires --baseline",
		},
		{
			name:    "update with dry-run",
			args:    []string{"--config", missing, "--baseline=b.json", "--baseline-update", "--dry-run"},
			wantSub: "--baseline-update cannot be used with --dry-run",
		},
		{
			name:    "update with run-mutant-id",
			args:    []string{"--config", missing, "--baseline=b.json", "--baseline-update", "--run-mutant-id=a.go:F:T#1"},
			wantSub: "--baseline-update cannot be used with --run-mutant-id",
		},
		{
			name:    "update with changed-since",
			args:    []string{"--config", missing, "--baseline=b.json", "--baseline-update", "--changed-since=HEAD~1"},
			wantSub: "--baseline-update cannot be used with --changed-since",
		},
		{
			name:    "update with shard",
			args:    []string{"--config", missing, "--baseline=b.json", "--baseline-update", "--shard=1/4"},
			wantSub: "--baseline-update cannot be used with --shard",
		},
		{
			name:    "shard with run-mutant-id",
			args:    []string{"--config", missing, "--shard=1/4", "--run-mutant-id=a.go:F:T#1"},
			wantSub: "--shard cannot be used with --run-mutant-id",
		},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := parseFlags(tc.args)
			if err != nil {
				t.Fatalf("parseFlags: %v", err)
			}
			_, _, err = loadConfig(opts)
			if err == nil {
				t.Fatalf("expected usage error containing %q, got nil", tc.wantSub)
			}
			if gotCode := exitCodeForError(err); gotCode != exitCodeUsageError {
				t.Errorf("exit code = %d, want %d (err=%v)", gotCode, exitCodeUsageError, err)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("err = %q, want substring %q", err, tc.wantSub)
			}
		})
	}
}

func TestParseShardFlags(t *testing.T) {
	opts, err := parseFlags([]string{"--shard=2/4", "./pkg/a"})
	if err != nil {
		t.Fatalf("parseFlags --shard: %v", err)
	}
	if opts.shard.Index != 2 || opts.shard.Total != 4 {
		t.Fatalf("shard = %+v, want {2 4}", opts.shard)
	}

	opts, err = parseFlags([]string{"-s", "1/3", "./..."})
	if err != nil {
		t.Fatalf("parseFlags -s: %v", err)
	}
	if opts.shard.Index != 1 || opts.shard.Total != 3 {
		t.Fatalf("shorthand shard = %+v, want {1 3}", opts.shard)
	}

	if _, err := parseFlags([]string{"--shard=5/4", "./..."}); err == nil || exitCodeForError(err) != exitCodeUsageError {
		t.Fatalf("invalid shard err=%v (code=%d), want usage error", err, exitCodeForError(err))
	}
}
