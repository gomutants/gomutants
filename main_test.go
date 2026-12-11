package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gomutants/gomutants/internal/cache"
	"github.com/gomutants/gomutants/internal/config"
	"github.com/gomutants/gomutants/internal/coverage"
	"github.com/gomutants/gomutants/internal/discover"
	"github.com/gomutants/gomutants/internal/mutator"
	"github.com/gomutants/gomutants/internal/report"
	"github.com/gomutants/gomutants/internal/runner"
)

// captureOutput swaps the package-level stdout writer with a bytes.Buffer
// and returns the captured text plus the function's error.
func captureOutput(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	orig := stdout
	stdout = &buf
	defer func() { stdout = orig }()
	err := fn()
	return buf.String(), err
}

// captureStderr swaps the package-level stderr writer for the duration of
// fn so tests can assert against warnings/notes (e.g. the "no testable
// mutants discovered; --threshold-efficacy not evaluated" message).
func captureStderr(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	orig := stderr
	stderr = &buf
	defer func() { stderr = orig }()
	err := fn()
	return buf.String(), err
}

func requireExitCode(t *testing.T, err error, want int) {
	t.Helper()
	if err == nil {
		t.Fatalf("exit code = 0, want %d", want)
	}
	if got := exitCodeForError(err); got != want {
		t.Fatalf("exit code = %d, want %d (error: %v)", got, want, err)
	}
}

func TestRunVersion(t *testing.T) {
	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"--version"})
	})
	if err != nil {
		t.Fatalf("run --version: %v", err)
	}
	// Under `go test`, version falls back to "dev" (Main.Version is
	// "(devel)"); commit/buildDate may be either the sentinel defaults
	// or vcs.revision/vcs.time depending on how the test was built, so
	// only assert structure, not exact values.
	if !strings.HasPrefix(out, "gomutants vdev (commit: ") {
		t.Errorf("version output prefix: got %q", out)
	}
	if !strings.Contains(out, ", built: ") || !strings.HasSuffix(out, ")\n") {
		t.Errorf("version output structure: got %q", out)
	}
}

func TestRunUnleash(t *testing.T) {
	// "unleash" should be stripped — then --version runs normally.
	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"unleash", "--version"})
	})
	if err != nil {
		t.Fatalf("run unleash --version: %v", err)
	}
	if !strings.Contains(out, "gomutants vdev") {
		t.Errorf("unleash: expected version output, got %q", out)
	}
}

func TestRunListMutators(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "broken.yml"), []byte("only: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(orig); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	}()

	var out string
	stderrText, err := captureStderr(t, func() error {
		var runErr error
		out, runErr = captureOutput(t, func() error {
			return run(context.Background(), []string{
				"--config", "broken.yml",
				"--list-mutators",
				"not-a-package",
			})
		})
		return runErr
	})
	if err != nil {
		t.Fatalf("run --list-mutators: %v", err)
	}
	if stderrText != "" {
		t.Errorf("--list-mutators wrote stderr: %q", stderrText)
	}

	catalog := mutator.NewRegistry().Catalog()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if got, want := len(lines), len(catalog); got != want {
		t.Fatalf("got %d catalog lines, want %d:\n%s", got, want, out)
	}
	for i, entry := range catalog {
		line := lines[i]
		if !strings.HasPrefix(line, string(entry.Type)+" ") {
			t.Errorf("line %d = %q, want type %q first", i, line, entry.Type)
			continue
		}
		descriptionAt := strings.Index(line, entry.Description)
		exampleAt := strings.Index(line, entry.Example)
		if descriptionAt < 0 || exampleAt < descriptionAt+len(entry.Description) {
			t.Errorf("line %d = %q, want description %q followed by example %q",
				i, line, entry.Description, entry.Example)
		}
	}

	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Name() != "broken.yml" {
		t.Errorf("--list-mutators created project artifacts: %v", files)
	}
}

func TestRunListMutatorsWithUnleashPrefix(t *testing.T) {
	plain, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"--list-mutators"})
	})
	if err != nil {
		t.Fatalf("run --list-mutators: %v", err)
	}
	prefixed, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"unleash", "--list-mutators"})
	})
	if err != nil {
		t.Fatalf("run unleash --list-mutators: %v", err)
	}
	if prefixed != plain {
		t.Errorf("unleash catalog differs\nplain:\n%s\nprefixed:\n%s", plain, prefixed)
	}
}

func TestRunInvalidFlag(t *testing.T) {
	_, err := captureStderr(t, func() error {
		return run(context.Background(), []string{"--invalid-flag"})
	})
	requireExitCode(t, err, exitCodeUsageError)
}

func TestRunInvalidFlagValuesExitUsage(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"integer", []string{"-w", "auto"}},
		{"boolean", []string{"--exclude-calls-defaults=maybe"}},
		{"duration", []string{"--checkpoint-interval=eventually"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := captureStderr(t, func() error {
				return run(context.Background(), tc.args)
			})
			requireExitCode(t, err, exitCodeUsageError)
		})
	}
}

func TestRunHelpExitsSuccessfully(t *testing.T) {
	output, err := captureStderr(t, func() error {
		return run(context.Background(), []string{"--help"})
	})
	if err != nil {
		t.Fatalf("run --help: %v", err)
	}
	if !strings.Contains(output, "Usage of gomutants:") {
		t.Errorf("help output missing usage header: %q", output)
	}
	if !strings.Contains(output, "-list-mutators") {
		t.Errorf("help output missing --list-mutators: %q", output)
	}
}

func TestRunNegativeTestCPU(t *testing.T) {
	err := run(context.Background(), []string{"--test-cpu", "-1"})
	requireExitCode(t, err, exitCodeUsageError)
	if !strings.Contains(err.Error(), "test-cpu") {
		t.Errorf("error should mention test-cpu, got: %v", err)
	}
}

func TestRunSemanticConfigErrorsExitUsage(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"conflicting verbosity", []string{"--quiet", "--verbose"}},
		{"unsupported annotations", []string{"--annotations=gitlab"}},
		{"integration coverpkg conflict", []string{"--integration", "--coverpkg=./..."}},
		{"managed test flag", []string{"--test-flags=-overlay=x"}},
		{"invalid exclude-files pattern", []string{"--exclude-files=["}},
		{"invalid exclude-calls pattern", []string{"--exclude-calls=*"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := run(context.Background(), tc.args)
			requireExitCode(t, err, exitCodeUsageError)
		})
	}
}

func runCLIExitCodeHelper(t *testing.T, helperEnv string) bool {
	t.Helper()
	if os.Getenv(helperEnv) != "1" {
		return false
	}

	separator := slices.Index(os.Args, "--")
	if separator < 0 {
		t.Fatal("helper invocation missing -- separator")
	}
	os.Args = append([]string{"gomutants"}, os.Args[separator+1:]...)
	main()
	return true
}

func TestCLIExitCodes(t *testing.T) {
	const helperEnv = "GOMUTANTS_TEST_MAIN_HELPER"
	if runCLIExitCodeHelper(t, helperEnv) {
		return
	}

	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "go.mod"), []byte("module testmod\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		args []string
		want int
	}{
		{"help", []string{"--help"}, 0},
		{"unknown flag", []string{"--totally-bad-flag", "./pkg"}, exitCodeUsageError},
		{"invalid flag value", []string{"-w", "auto", "./pkg"}, exitCodeUsageError},
		{"unbuildable target", []string{"./pkg-that-does-not-exist"}, exitCodeRuntimeError},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"-test.run=^TestCLIExitCodes$", "--"}, tc.args...)
			cmd := exec.Command(os.Args[0], args...)
			cmd.Dir = projectDir
			cmd.Env = append(os.Environ(), helperEnv+"=1")
			output, err := cmd.CombinedOutput()
			got := 0
			if err != nil {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatalf("running helper: %v", err)
				}
				got = exitErr.ExitCode()
			}
			if got != tc.want {
				t.Fatalf("exit code = %d, want %d\noutput:\n%s", got, tc.want, output)
			}
		})
	}
}

func TestReadModuleName(t *testing.T) {
	dir := t.TempDir()
	goMod := `module github.com/example/project

go 1.26
`
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}

	name, err := readModuleName(dir)
	if err != nil {
		t.Fatalf("readModuleName: %v", err)
	}
	if name != "github.com/example/project" {
		t.Errorf("module name=%q, want %q", name, "github.com/example/project")
	}
}

func TestReadModuleNameMissing(t *testing.T) {
	_, err := readModuleName("/nonexistent")
	if err == nil {
		t.Fatal("expected error for missing go.mod")
	}
}

func TestReadModuleNameNoModule(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("go 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := readModuleName(dir)
	if err == nil {
		t.Fatal("expected error for go.mod without module line")
	}
}

// TestRunAllLongFlags exercises each long-form flag so removing any
// fs.XxxVar registration breaks the parse. Uses --dry-run to avoid the
// slow mutation phase.
func TestRunAllLongFlags(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int { return a + b }\n",
		"add_test.go": "package testmod\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(1,2) != 3 { t.Fatal(\"wrong\") } }\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	outPath := filepath.Join(dir, "report.json")
	args := []string{
		"--workers", "1",
		"--timeout-coefficient", "5",
		"--coverpkg", "testmod",
		"--output", outPath,
		"--config", ".gomutants.yml",
		"--disable", "BRANCH_IF",
		"--checkpoint-interval", "5s",
		"--dry-run",
		"--verbose",
		"testmod",
	}
	out, err := captureOutput(t, func() error {
		return run(context.Background(), args)
	})
	if err != nil {
		t.Fatalf("run with all long flags: %v", err)
	}
	// Dry-run prints "[PENDING]" or "[NOT COVERED]" markers per mutant.
	if !strings.Contains(out, "gomutants vdev") {
		t.Errorf("missing header: %q", out)
	}
	if !strings.Contains(out, "Target: [testmod]") {
		t.Errorf("missing target line: %q", out)
	}
	if !strings.Contains(out, "Workers: 1") {
		t.Errorf("missing workers line: %q", out)
	}
	// Phase banners AND their paired PhaseDone outputs, as joined strings.
	// Checking only the prefix lets STATEMENT_REMOVE on PhaseDone(...) calls
	// survive (the overall output still has "done (" strings from other
	// phases). We check the full "Phase... PhaseDone" pair.
	joined := []string{
		"Resolving packages... done (1 packages)",
		"Collecting coverage... done (", // "done (Ns)" — duration varies
		"Measuring baseline... done (",  // "done (Ns, timeout: Ns)"
		"Discovering mutants... ",       // "N found (N not covered, N to test)"
	}
	for _, s := range joined {
		if !strings.Contains(out, s) {
			t.Errorf("missing output %q: full output:\n%s", s, out)
		}
	}
}

// TestRunWarnsOnUnknownMutatorName asserts a typo in --only / --disable
// surfaces as a stderr warning instead of silently filtering nothing
// (--disable) or everything (--only). The "ignored" wording is part of
// the contract — the warning has to communicate that the run continues
// with the remaining valid names.
func TestRunWarnsOnUnknownMutatorName(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int { return a + b }\n",
		"add_test.go": "package testmod\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(1,2) != 3 { t.Fatal(\"wrong\") } }\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	stderrText, err := captureStderr(t, func() error {
		return run(context.Background(), []string{
			"--only", "ARITHMETIC_BASE,ARTIHMETIC_BASE",
			"--disable", "BOGUS_MUTATOR",
			"--dry-run", "testmod",
		})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(stderrText, `unknown mutator "ARTIHMETIC_BASE" in --only`) {
		t.Errorf("expected --only typo warning, got: %q", stderrText)
	}
	if !strings.Contains(stderrText, `unknown mutator "BOGUS_MUTATOR" in --disable`) {
		t.Errorf("expected --disable typo warning, got: %q", stderrText)
	}
	const hint = `gomutants: run "gomutants --list-mutators" to see valid mutator names`
	if got := strings.Count(stderrText, hint); got != 1 {
		t.Errorf("expected one catalog hint, got %d in: %q", got, stderrText)
	}
}

// TestRunOnlyFlag exercises --only (separate test because it disables all
// other mutators).
func TestRunOnlyFlag(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int { return a + b }\n",
		"add_test.go": "package testmod\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(1,2) != 3 { t.Fatal(\"wrong\") } }\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	_, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"--only", "ARITHMETIC_BASE", "--dry-run", "testmod"})
	})
	if err != nil {
		t.Fatalf("run --only: %v", err)
	}
}

// TestRunShortFlags exercises -w, -o, -v short-form flags, killing
// STATEMENT_REMOVE mutants on those fs.XxxVar shorthand registrations.
func TestRunShortFlags(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int { return a + b }\n",
		"add_test.go": "package testmod\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(1,2) != 3 { t.Fatal(\"wrong\") } }\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	outPath := filepath.Join(dir, "r.json")
	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{
			"-w", "1", "-o", outPath, "-v", "--dry-run", "testmod",
		})
	})
	if err != nil {
		t.Fatalf("run with short flags: %v", err)
	}
	if !strings.Contains(out, "Workers: 1") {
		t.Errorf("short -w didn't set workers: %q", out)
	}
	// Verbose mode triggers per-mutant markers like "[PENDING]" or "[NOT COVERED]".
	if !strings.Contains(out, "[") || !strings.Contains(out, "]") {
		t.Errorf("short -v verbose output missing brackets: %q", out)
	}
}

// TestRunPendingCountExact asserts the exact "N found (N not covered, N to test)"
// output for a known-shape testmod. Kills INCREMENT_DECREMENT on pendingCount++
// and notCoveredCount++, STATEMENT_REMOVE on those assignments, and
// CONDITIONALS_NEGATION on the status-comparison branches.
func TestRunPendingCountExact(t *testing.T) {
	dir := t.TempDir()
	// Two functions: Add is covered by TestAdd; Unused is not covered.
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"lib.go":      "package testmod\n\nfunc Add(a, b int) int { return a + b }\n\nfunc Unused(x, y int) int { return x + y }\n",
		"lib_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) { if Add(1,2) != 3 { t.Fatal(\"wrong\") } }\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{
			"--only", "ARITHMETIC_BASE",
			"--dry-run",
			"testmod",
		})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	// Expected: 2 ARITHMETIC_BASE mutants total (Add's +, Unused's +).
	// Add is covered -> 1 to test. Unused is not covered -> 1 not covered.
	want := "2 found (1 not covered, 1 to test)"
	if !strings.Contains(out, want) {
		t.Errorf("expected counts %q in output, got: %q", want, out)
	}
}

// TestRunConfigLoadError kills BRANCH_IF on the config.Load error check.
// config.Load returns the *default* Config alongside its error, so the
// elided body lets cfg.ApplyFlags work fine and downstream calls run
// normally — the only signal that the error wasn't honored is that the
// returned err originates from a later step (resolve/coverage) rather
// than from config parsing. We assert the error message wraps config
// parsing to lock that distinction in.
func TestRunConfigLoadError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"),
		[]byte("module testmod\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Config with invalid YAML.
	cfgPath := filepath.Join(dir, "bad.yml")
	if err := os.WriteFile(cfgPath, []byte("not: valid: yaml: at: all:\n  : : :"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)
	err := run(context.Background(), []string{"--config", cfgPath, "--dry-run", "testmod"})
	requireExitCode(t, err, exitCodeUsageError)
	if !strings.Contains(err.Error(), "config") && !strings.Contains(err.Error(), "yaml") {
		t.Errorf("error should originate from config.Load, got: %v — BRANCH_IF on the err-return body lets config errors fall through to a later step", err)
	}
}

// TestRunMemoryCapErrorsExitUsage: a memory cap that doesn't parse is a
// usage error, from the flag or from .gomutants.yml. Each run is a dry
// run of a one-file module, so one that wrongly goes ahead ends in
// seconds rather than mutation-testing the working directory.
func TestRunMemoryCapErrorsExitUsage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module testmod\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package testmod\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "cap.yml")
	if err := os.WriteFile(cfgPath, []byte("memory-cap: nope\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	for _, args := range [][]string{
		{"--memory-cap=3GB"},
		{"--memory-cap=0GiB"},
		{"--config", cfgPath},
	} {
		err := run(context.Background(), append(args, "--cache=off", "--dry-run", "testmod"))
		requireExitCode(t, err, exitCodeUsageError)
		if !strings.Contains(err.Error(), "memory-cap") {
			t.Errorf("%v: error should name memory-cap, got: %v", args, err)
		}
	}
}

// TestParseFlagsMemoryCap: a valid --memory-cap is parsed into the config.
// TestRunMemoryCapErrorsExitUsage can't tell: a flag that isn't defined
// is a usage error naming memory-cap too.
func TestParseFlagsMemoryCap(t *testing.T) {
	t.Chdir(t.TempDir())
	opts, err := parseFlags([]string{"--memory-cap=4GiB", "./..."})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	cfg, _, err := loadConfig(opts)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.MemoryCap != "4GiB" {
		t.Errorf("MemoryCap = %q, want 4GiB", cfg.MemoryCap)
	}
}

// TestLoadConfigMemoryCap: loadConfig hands on the cap it parsed: as
// set, unset as the 2 GiB default, and off as config.NoMemoryCap, not as
// 0, which the pool reads as unset.
func TestLoadConfigMemoryCap(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, tt := range []struct {
		args []string
		want int64
	}{
		{nil, 2 << 30},
		{[]string{"--memory-cap=4GiB"}, 4 << 30},
		{[]string{"--memory-cap=off"}, config.NoMemoryCap},
	} {
		opts, err := parseFlags(tt.args)
		if err != nil {
			t.Fatalf("%v: parseFlags: %v", tt.args, err)
		}
		_, filters, err := loadConfig(opts)
		if err != nil {
			t.Fatalf("%v: loadConfig: %v", tt.args, err)
		}
		if filters.memCap != tt.want {
			t.Errorf("%v: memCap = %d, want %d", tt.args, filters.memCap, tt.want)
		}
	}
}

// TestRunResolvePackagesError kills BRANCH_IF on the discover.ResolvePackages
// error check by pointing at a package pattern go-list can't resolve.
func TestRunResolvePackagesError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"),
		[]byte("module testmod\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)
	err := run(context.Background(), []string{"--dry-run", "completely/nonexistent/package/xyz"})
	requireExitCode(t, err, exitCodeRuntimeError)
}

// TestRunCoverageError kills BRANCH_IF on the runner.RunCoverage error check
// by providing a package with a failing test.
func TestRunCoverageError(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int { return a + b }\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) { t.Fatal(\"always fail\") }\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)
	// Non-dry-run so coverage collection actually runs.
	err := run(context.Background(), []string{
		"--only", "ARITHMETIC_BASE",
		"-w", "1",
		"-o", filepath.Join(dir, "report.json"),
		"testmod",
	})
	requireExitCode(t, err, exitCodeRuntimeError)
}

func TestRunDryRun(t *testing.T) {
	// Create a minimal Go project.
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Change to the temp dir so go list works.
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	err := run(context.Background(), []string{"--dry-run", "--only", "ARITHMETIC_BASE", "testmod"})
	if err != nil {
		t.Fatalf("run --dry-run: %v", err)
	}
}

func TestRunFullPipeline(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess-spawning test in short mode (self-mutation guard)")
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	outPath := filepath.Join(dir, "report.json")
	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{
			"--only", "ARITHMETIC_BASE",
			"-w", "1",
			"-o", outPath,
			"testmod",
		})
	})
	if err != nil {
		t.Fatalf("run full pipeline: %v", err)
	}

	// Verify every phase-banner line and the final report line.
	mustContain := []string{
		"gomutants vdev",
		"Target: [testmod]",
		"Workers: 1 | Mutations: 1 types enabled",
		"Resolving packages...",
		"done (1 packages)",
		"Collecting coverage...",
		"Measuring baseline...",
		"Discovering mutants...",
		"Building per-test coverage map...",
		"Killed:",
		"Lived:",
		"Efficacy:",
		"Report: " + outPath,
	}
	for _, s := range mustContain {
		if !strings.Contains(out, s) {
			t.Errorf("output missing %q; full output:\n%s", s, out)
		}
	}

	// Verify report was written.
	if _, err := os.Stat(outPath); err != nil {
		t.Fatalf("report not written: %v", err)
	}
}

// TestRunQuietConflictsWithVerbose pins the early-return on the
// --quiet --verbose conflict. The check runs before any work, so the
// error must come back without any setup or stdout side effects.
func TestRunQuietConflictsWithVerbose(t *testing.T) {
	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"--quiet", "--verbose"})
	})
	if err == nil {
		t.Fatal("expected --quiet --verbose to error")
	}
	requireExitCode(t, err, exitCodeUsageError)
	if !strings.Contains(err.Error(), "--quiet and --verbose") {
		t.Errorf("error should call out the conflicting flags, got: %v", err)
	}
	if out != "" {
		t.Errorf("conflict check must short-circuit before any stdout, got %q", out)
	}
}

// The --test-flags guard is pinned by three tests rather than one, split
// along the three things it has to get right: reject every spelling that
// can override a managed flag, accept everything else (including raw
// test-binary fields after -args), and name the flag the way the user wrote
// it. They share the flagCases shape below.
type flagCases = []struct {
	name  string
	flags []string
}

// TestCheckTestFlagsRejects covers the guard's reason for existing: a
// managed flag must be caught in every spelling that reaches the go command
// or its generated test flags, because each one fails silently rather than
// loudly.
func TestCheckTestFlagsRejects(t *testing.T) {
	rejected := flagCases{
		{"single dash with value", []string{"-overlay=/tmp/x.json"}},
		{"double dash", []string{"--overlay=/tmp/x.json"}},
		{"space-separated value", []string{"-overlay", "/tmp/x.json"}},
		{"bare flag", []string{"-c"}},
		{"not first", []string{"-short", "-run=TestFoo"}},
		{"coverprofile", []string{"-coverprofile=/tmp/c.out"}},
		{"coverpkg", []string{"-coverpkg=./..."}},
		{"binary output", []string{"-o=/tmp/bin"}},
		{"exec wrapper", []string{"-exec=wine"}},
		// A non-flag field *before* the managed one, so the scan has to
		// carry on past it. INVERT_LOOP_CTRL (an early `break` or
		// `return`) would abandon the loop at "all=-N" and let -overlay
		// through; only an ordering like this catches that, since the
		// accept-side `{"-gcflags", "c"}` case ends on the non-flag field.
		{"managed flag after a non-flag value", []string{"-gcflags", "all=-N", "-overlay=x"}},
		// -timeout is enforced by the context deadline each test-binary
		// run gets in Worker.Test. A longer user value is capped by it and
		// still lands as TIMED_OUT, so passing it through would be a lie.
		{"timeout", []string{"-timeout=30s"}},
		// `go test` forwards a `-test.`-prefixed flag straight to the test
		// binary, where it beats the one gomutants set: `go test -run=A
		// -test.run=B` runs B, and `-test.coverprofile` writes the profile
		// somewhere RunCoverage never looks. Reading these as flags named
		// "test.run" / "test.coverprofile" would wave through exactly the
		// override the un-prefixed names are rejected for.
		{"test-prefixed run", []string{"-test.run=TestFoo"}},
		{"test-prefixed run, double dash", []string{"--test.run=TestFoo"}},
		{"test-prefixed coverprofile", []string{"-test.coverprofile=/tmp/c.out"}},
		{"test-prefixed timeout", []string{"-test.timeout=30s"}},
		// -args makes unprefixed fields belong to the test binary, but the
		// direct binary spelling still overrides gomutants' generated flag.
		{"test-prefixed run after args", []string{"-args", "-test.run=TestFoo"}},
		{"test-prefixed coverprofile after args", []string{"--args", "-test.coverprofile=/tmp/c.out"}},
		// A boundary token is only a boundary if the go command read it as
		// one. `go test pkg -bench -args -overlay=x` binds "-args" to -bench,
		// so -overlay is parsed by the go command after all and replaces the
		// mutation overlay: no mutant is applied and every one "survives".
		// Relaxing behind a boundary that was never there would wave through
		// exactly what this guard exists to stop, so an ambiguous preceding
		// flag keeps the scan strict.
		{"managed flag behind a consumable args", []string{"-bench", "-args", "-overlay=/tmp/x.json"}},
		{"managed flag behind a consumable terminator", []string{"-bench", "--", "-overlay=/tmp/x.json"}},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			err := checkTestFlags(tc.flags)
			if err == nil {
				t.Fatalf("checkTestFlags(%v) = nil, want an error", tc.flags)
			}
			if !strings.Contains(err.Error(), "--test-flags") {
				t.Errorf("error should name the flag that carried the value, got: %v", err)
			}
		})
	}
}

// TestCheckTestFlagsErrorEchoesSpelling pins the wording: the message must
// quote the flag as typed. Being told "-run is managed" after passing
// `-test.run` reads like the wrong flag was rejected, and sends the reader
// looking for a `-run` they never wrote.
func TestCheckTestFlagsErrorEchoesSpelling(t *testing.T) {
	for _, spelled := range []string{"-test.run", "--overlay", "-coverprofile"} {
		t.Run(spelled, func(t *testing.T) {
			err := checkTestFlags([]string{spelled + "=x"})
			if err == nil {
				t.Fatalf("checkTestFlags(%q) = nil, want an error", spelled)
			}
			if !strings.Contains(err.Error(), spelled) {
				t.Errorf("error must echo %q as typed, got: %v", spelled, err)
			}
		})
	}
}

// TestCheckTestFlagsAccepts matters as much as the rejections: an
// over-eager match would block the exact use case --test-flags exists for.
func TestCheckTestFlagsAccepts(t *testing.T) {
	accepted := flagCases{
		{"nil", nil},
		{"the motivating case", []string{"-rapid.checks=20"}},
		{"short", []string{"-short"}},
		{"race and count", []string{"-race", "-count=2"}},
		// Once the package has already been parsed, -args is the only way to
		// pass a test-binary flag whose name also belongs to the go command.
		// Neither name here is one gomutants manages, so both are accepted
		// whether or not the boundary itself was read as one.
		{"args with colliding go flag", []string{"-args", "-x"}},
		{"double-dash args with colliding test flag", []string{"-race", "--args", "-short"}},
		// Managed-looking unprefixed names after -args belong to a custom test
		// binary flag and cannot override gomutants' already-parsed settings.
		// This is the relaxation the boundary buys, so the boundary has to be
		// unambiguous: nothing precedes it here that could have consumed it.
		{"custom managed-looking flag after args", []string{"-args", "-run=custom"}},
		// The same relaxation behind a preceding flag, which only stays
		// available because the inline value makes it plain that -bench did
		// not consume the -args. Without the `=` this is rejected; that pair
		// is what pins the syntactic test rather than a blanket allow.
		{"inline value keeps the args boundary", []string{"-bench=.", "-args", "-run=custom"}},
		// The flag terminator makes all remaining fields positional arguments
		// to the test binary, so they cannot override gomutants either.
		{"terminator", []string{"--", "-test.run=positional"}},
		// A managed name appearing as a *value* rather than a flag: the
		// non-flag skip must let it through, or `-gcflags c` and friends
		// would be rejected for spelling a managed flag by coincidence.
		{"managed name as a value", []string{"-gcflags", "c"}},
		// Prefix-adjacent to managed names: matching is on the whole flag
		// name, so these must not be caught by a sloppy HasPrefix.
		{"prefix-adjacent to a managed name", []string{"-count=2", "-cpu=4", "-run.notreal"}},
		{"parallel", []string{"-parallel=4"}},
		// Only a leading `test.` is stripped, and only as a whole segment.
		// Over-trimming here would reject an unrelated third-party flag.
		{"test-prefixed but unmanaged", []string{"-test.short", "-test.v"}},
		{"name merely starting with test", []string{"-testdata=x", "-testify.m=y"}},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkTestFlags(tc.flags); err != nil {
				t.Errorf("checkTestFlags(%v) = %v, want nil", tc.flags, err)
			}
		})
	}
}

// TestTimeoutPolicyFor covers the config→policy mapping. --test-flags no
// longer changes it: the per-test timings are measured with the same
// flags as the mutant runs, so they can size deadlines either way.
// Compared as a whole struct so a STATEMENT_REMOVE on any assignment in
// timeoutPolicyFor shows up, without a per-field if apiece.
func TestTimeoutPolicyFor(t *testing.T) {
	const (
		global = 42 * time.Second
		margin = 2.5
		floor  = 3 * time.Second
	)
	want := func(adaptive bool) runner.TimeoutPolicy {
		return runner.TimeoutPolicy{Global: global, Margin: margin, Min: floor, Adaptive: adaptive}
	}
	cases := []struct {
		name string
		cfg  config.Config
		want runner.TimeoutPolicy
	}{
		{"no test flags", config.Config{AdaptiveTimeout: true}, want(true)},
		{"test flags set", config.Config{TestFlags: "-race", AdaptiveTimeout: true}, want(true)},
		{"adaptive off", config.Config{TestFlags: "-short", AdaptiveTimeout: false}, want(false)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.cfg.TimeoutMargin = margin
			tc.cfg.TimeoutMin = floor
			if got := timeoutPolicyFor(&tc.cfg, global); got != tc.want {
				t.Errorf("timeoutPolicyFor(--test-flags=%q) = %+v, want %+v", tc.cfg.TestFlags, got, tc.want)
			}
		})
	}
}

// TestTimeoutPolicyForFloorsCeiling (#106): with adaptive sizing on, a
// ceiling below --timeout-min rises to it, as a mutant falling back to
// the ceiling must get no less than the floor every mutant is promised.
// With it off, --timeout-min doesn't apply, and the ceiling stays as
// measured; a ceiling at the floor or above stays as it is either way.
func TestTimeoutPolicyForFloorsCeiling(t *testing.T) {
	const floor = 2 * time.Second
	cases := []struct {
		name     string
		adaptive bool
		global   time.Duration
		want     time.Duration
	}{
		{"adaptive, ceiling below the floor", true, 1887 * time.Millisecond, floor},
		{"adaptive, ceiling at the floor", true, floor, floor},
		{"adaptive, ceiling above the floor", true, 3 * time.Second, 3 * time.Second},
		{"adaptive off, ceiling below the floor", false, 1887 * time.Millisecond, 1887 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{TimeoutMargin: 3, TimeoutMin: floor, AdaptiveTimeout: tc.adaptive}
			if got := timeoutPolicyFor(&cfg, tc.global).Global; got != tc.want {
				t.Errorf("Global = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestRunRejectsManagedTestFlags pins the guard at the run() boundary,
// not just on the helper: the check must sit after ApplyFlags and abort
// before any work happens.
func TestRunRejectsManagedTestFlags(t *testing.T) {
	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"--test-flags", "-overlay=/tmp/x.json", "testmod"})
	})
	if err == nil {
		t.Fatal("expected --test-flags -overlay to error")
	}
	requireExitCode(t, err, exitCodeUsageError)
	if !strings.Contains(err.Error(), "-overlay") {
		t.Errorf("error should name the rejected flag, got: %v", err)
	}
	if out != "" {
		t.Errorf("the check must short-circuit before any stdout, got %q", out)
	}
}

// TestRunRejectsManagedTestFlagsFromYAML pins the *placement* of the
// guard: it runs after ApplyFlags, so a value that arrived from
// .gomutants.yml is screened too. Hoisting the check above the merge
// would pass this project straight through.
func TestRunRejectsManagedTestFlagsFromYAML(t *testing.T) {
	dir := setupTinyProject(t)
	cfgPath := filepath.Join(dir, ".gomutants.yml")
	if err := os.WriteFile(cfgPath, []byte("test-flags: \"-overlay=x\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := run(context.Background(), []string{"--config", cfgPath, "testmod"})
	requireExitCode(t, err, exitCodeUsageError)
	if !strings.Contains(err.Error(), "-overlay") {
		t.Fatalf("YAML-supplied managed flag must be rejected, got err: %v", err)
	}
}

// TestRunTestFlagsRepeatAccumulate pins the fs.Func accumulation: a second
// --test-flags must add to the first, not replace it. Verified through the
// config the CLI layer builds, since that is what every consumer reads.
func TestRunTestFlagsRepeatAccumulate(t *testing.T) {
	// A managed flag in the *second* occurrence only errors if that
	// occurrence survived the join — a last-one-wins bug would drop the
	// first, and an overwrite bug would drop the second.
	err := run(context.Background(), []string{"--test-flags", "-short", "--test-flags", "-overlay=x", "testmod"})
	if err == nil || !strings.Contains(err.Error(), "-overlay") {
		t.Fatalf("second --test-flags value must survive the join, got err: %v", err)
	}
	err = run(context.Background(), []string{"--test-flags", "-overlay=x", "--test-flags", "-short", "testmod"})
	if err == nil || !strings.Contains(err.Error(), "-overlay") {
		t.Fatalf("first --test-flags value must survive the join, got err: %v", err)
	}
}

// TestRunQuietSuppressesProgressKeepsSummary mirrors TestRunFullPipeline's
// fixture so any drift in non-quiet output is caught by that test, not this one.
func TestRunQuietSuppressesProgressKeepsSummary(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess-spawning test in short mode (self-mutation guard)")
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	outPath := filepath.Join(dir, "report.json")
	htmlPath := filepath.Join(dir, "report.html")
	strykerPath := filepath.Join(dir, "stryker.json")
	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{
			"--only", "ARITHMETIC_BASE",
			"-w", "1",
			"-o", outPath,
			"--html-output", htmlPath,
			"--stryker-output", strykerPath,
			"--cache=off",
			"--quiet",
			"testmod",
		})
	})
	if err != nil {
		t.Fatalf("run --quiet: %v", err)
	}

	mustNotContain := []string{
		"gomutants v",
		"Target:",
		"Workers:",
		"Resolving packages...",
		"Collecting coverage...",
		"Measuring baseline...",
		"Discovering mutants...",
		"Building per-test coverage map...",
		"Report:",
		"Stryker report:",
		"HTML report:",
	}
	for _, s := range mustNotContain {
		if strings.Contains(out, s) {
			t.Errorf("--quiet stdout must not contain %q; full output:\n%s", s, out)
		}
	}

	mustContain := []string{
		"Killed:",
		"Lived:",
		"Efficacy:",
	}
	for _, s := range mustContain {
		if !strings.Contains(out, s) {
			t.Errorf("--quiet stdout must still contain %q; full output:\n%s", s, out)
		}
	}

	// Report files are still written — quiet trims chatter, not artifacts.
	for _, p := range []string{outPath, htmlPath, strykerPath} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("report not written under --quiet: %v", err)
		}
	}
}

// TestRunQuietShorthand kills STATEMENT_REMOVE on the `-q` fs.BoolVar
// shorthand registration. The end-to-end behavior is exhaustively
// covered by TestRunQuietSuppressesProgressKeepsSummary; here we only
// need a single smoking-gun assertion that `-q` plumbed cfg.Quiet
// through to the Terminal.
func TestRunQuietShorthand(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int { return a + b }\n",
		"add_test.go": "package testmod\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(1,2) != 3 { t.Fatal(\"wrong\") } }\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"-q", "--dry-run", "--only", "ARITHMETIC_BASE", "testmod"})
	})
	if err != nil {
		t.Fatalf("run -q --dry-run: %v", err)
	}
	if strings.Contains(out, "gomutants v") {
		t.Errorf("-q should suppress header, got: %q", out)
	}
}

// TestRunThresholdEfficacy asserts that --threshold-efficacy=100 turns a
// surviving mutant into exit code 10 (gremlins-compat), and that the
// report is still written before that error fires. The "test" here calls
// the SUT but never asserts anything, so any ARITHMETIC_BASE mutation
// lives.
func TestRunThresholdEfficacy(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess-spawning test in short mode (self-mutation guard)")
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\t_ = Add(1, 2)\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	outPath := filepath.Join(dir, "report.json")
	_, err := captureOutput(t, func() error {
		return run(context.Background(), []string{
			"--only", "ARITHMETIC_BASE",
			"-w", "1",
			"-o", outPath,
			"--threshold-efficacy=100",
			"testmod",
		})
	})
	if err == nil {
		t.Fatal("expected --threshold-efficacy=100 to return an error when LIVED > 0")
	}
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != exitCodeEfficacy {
		t.Errorf("expected exitError code 10 (gremlins-compat), got: %v", err)
	}
	// Report must be written even when the gate fires — the action depends
	// on the JSON/Stryker outputs being available for upload after a fail.
	if _, statErr := os.Stat(outPath); statErr != nil {
		t.Errorf("report should be written before the gate fires: %v", statErr)
	}
}

// TestRunThresholdEfficacySilentWhenClean is the inverse: with no LIVED
// mutants (test asserts the result), --threshold-efficacy=100 must NOT
// return an error. Pins the `r.TestEfficacy < thresholdEfficacy` guard so a
// mutation that flips the comparison or drops the guard is observable.
func TestRunThresholdEfficacySilentWhenClean(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess-spawning test in short mode (self-mutation guard)")
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong\")\n\t}\n\tif Add(5, 7) != 12 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	_, err := captureOutput(t, func() error {
		return run(context.Background(), []string{
			"--only", "ARITHMETIC_BASE",
			"-w", "1",
			"-o", filepath.Join(dir, "report.json"),
			"--threshold-efficacy=100",
			"testmod",
		})
	})
	if err != nil {
		t.Fatalf("--threshold-efficacy=100 must not error when LIVED == 0: %v", err)
	}
}

// TestRunThresholdMcover pins the second gate: a function whose mutants
// are all NOT_COVERED (no test exercises it) drops mutant coverage to 0%,
// which must surface as exit code 11.
func TestRunThresholdMcover(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess-spawning test in short mode (self-mutation guard)")
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module testmod\n\ngo 1.26\n",
		// No test file references Add at all -> ARITHMETIC_BASE mutant on
		// `+` is NOT_COVERED. KILLED+LIVED == 0, NOT_COVERED == 1, so
		// gremlins-formula mcover = 0/1 = 0%.
		"add.go":      "package testmod\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestNoop(t *testing.T) {}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	_, err := captureOutput(t, func() error {
		return run(context.Background(), []string{
			"--only", "ARITHMETIC_BASE",
			"-w", "1",
			"-o", filepath.Join(dir, "report.json"),
			"--threshold-mcover=50",
			"testmod",
		})
	})
	if err == nil {
		t.Fatal("expected --threshold-mcover=50 to error when coverage is 0%")
	}
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != exitCodeMutantCoverage {
		t.Errorf("expected exitError code 11 (gremlins-compat), got: %v", err)
	}
}

// TestWarnInfraErrors pins the stderr note that keeps a partial run from
// looking complete in CI, where the terminal summary (stdout) is often
// discarded and only the exit code and the JSON report survive.
func TestWarnInfraErrors(t *testing.T) {
	var buf bytes.Buffer
	warnInfraErrors(&buf, &report.Report{MutantsInfraError: 3, MutantsTotal: 40})
	got := buf.String()
	if !strings.Contains(got, "3 of 40 mutants ended in INFRA ERROR") {
		t.Errorf("expected the infra-error warning with both counts, got %q", got)
	}

	buf.Reset()
	warnInfraErrors(&buf, &report.Report{MutantsTotal: 40})
	if buf.Len() != 0 {
		t.Errorf("expected silence when no mutant hit an infrastructure error, got %q", buf.String())
	}
}

// TestRunThresholdSkipsOnEmptyDiscovery pins the deviation from gremlins:
// when a threshold's denominator is zero (no mutants to evaluate), the
// gate is *skipped* with a stderr note rather than failing with a
// misleading "0% below N%" message. A function with no arithmetic
// operators yields zero ARITHMETIC_BASE mutants, so both K+L and
// K+L+NC are zero and both gates skip.
func TestRunThresholdSkipsOnEmptyDiscovery(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess-spawning test in short mode (self-mutation guard)")
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":        "module testmod\n\ngo 1.26\n",
		"greet.go":      "package testmod\n\nfunc Greet() string {\n\treturn \"hello\"\n}\n",
		"greet_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestGreet(t *testing.T) {\n\tif Greet() != \"hello\" {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	stderrText, err := captureStderr(t, func() error {
		_, runErr := captureOutput(t, func() error {
			return run(context.Background(), []string{
				"--only", "ARITHMETIC_BASE",
				"-w", "1",
				"-o", filepath.Join(dir, "report.json"),
				"--threshold-efficacy=80",
				"--threshold-mcover=60",
				"testmod",
			})
		})
		return runErr
	})
	if err != nil {
		t.Fatalf("threshold gates must skip (not error) on empty discovery: %v", err)
	}
	if !strings.Contains(stderrText, "--threshold-efficacy not evaluated") {
		t.Errorf("expected stderr to note the skipped efficacy gate, got: %q", stderrText)
	}
	// mcoverDenom == 0 only when KILLED+LIVED+NOT_COVERED == 0; here all
	// are zero because there are no mutants at all, so the mcover skip
	// note must also appear.
	if !strings.Contains(stderrText, "--threshold-mcover not evaluated") {
		t.Errorf("expected stderr to note the skipped mcover gate, got: %q", stderrText)
	}
}

// TestRunDryRunOutput asserts the exact dry-run line format, which kills
// STATEMENT_REMOVE on the dry-run Printf.
func TestRunDryRunOutput(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n",
	}
	for name, content := range files {
		os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644)
	}

	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"--dry-run", "--only", "ARITHMETIC_BASE", "testmod"})
	})
	if err != nil {
		t.Fatalf("run dry-run: %v", err)
	}
	// Dry-run should print at least one "[PENDING]" line for the + mutation.
	if !strings.Contains(out, "[PENDING]") {
		t.Errorf("expected [PENDING] marker in dry-run output: %q", out)
	}
	if !strings.Contains(out, "+ → -") {
		t.Errorf("expected '+ → -' in dry-run output: %q", out)
	}
}

// TestRunDefaultsToCurrentDirOnEmptyPackages kills BRANCH_IF on the
// `if len(packages) == 0 { packages = []string{"./..."} }` body. Without
// the default assignment, packages stays empty and ResolvePackages fails
// (or returns empty), so the test crashes or runs against zero packages.
func TestRunDefaultsToCurrentDirOnEmptyPackages(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"--dry-run", "--only", "ARITHMETIC_BASE"})
	})
	if err != nil {
		t.Fatalf("expected dry-run with default ./... to succeed: %v — BRANCH_IF on the empty-packages default leaves the pattern empty", err)
	}
	// Resolving packages should find the local module.
	if !strings.Contains(out, "Resolving packages... done (1 packages)") {
		t.Errorf("expected default ./... to resolve to 1 package, got: %q", out)
	}
}

// TestRunCoverageErrorMessage kills BRANCH_IF on the runner.RunCoverage
// err return by stubbing the call and asserting the err propagates with
// its original wrapping.
func TestRunCoverageErrorMessage(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	origCov := runCoverageFunc
	defer func() { runCoverageFunc = origCov }()
	runCoverageFunc = func(_ context.Context, _ string, _ []string, _, _, _ string, _ []string) (string, error) {
		return "", errors.New("inject coverage failure: marker_xyz")
	}

	err := run(context.Background(), []string{"--only", "ARITHMETIC_BASE", "-w", "1", "-o", filepath.Join(dir, "r.json"), "testmod"})
	if err == nil {
		t.Fatal("expected error from RunCoverage stub")
	}
	if !strings.Contains(err.Error(), "marker_xyz") {
		t.Errorf("err lost the underlying RunCoverage message; got: %v — BRANCH_IF on the err-return body lets a different (later) error surface", err)
	}
}

// TestRunMeasureBaselineErrorMessage kills BRANCH_IF on the runner.MeasureBaseline
// err return.
func TestRunMeasureBaselineErrorMessage(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	origM := measureBaselineFunc
	defer func() { measureBaselineFunc = origM }()
	measureBaselineFunc = func(_ context.Context, _ string, _ []string, _ string, _ []string) (time.Duration, error) {
		return 0, errors.New("inject baseline failure: marker_pdq")
	}

	err := run(context.Background(), []string{"--only", "ARITHMETIC_BASE", "-w", "1", "-o", filepath.Join(dir, "r.json"), "testmod"})
	if err == nil {
		t.Fatal("expected error from MeasureBaseline stub")
	}
	if !strings.Contains(err.Error(), "marker_pdq") {
		t.Errorf("err lost the MeasureBaseline message; got: %v", err)
	}
}

// TestRunParseProfileErrorMessage kills BRANCH_IF on the coverage.ParseBytes
// err return for the fresh-coverage branch (no --cache).
func TestRunParseProfileErrorMessage(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	origParse := parseBytesFunc
	defer func() { parseBytesFunc = origParse }()
	parseBytesFunc = func([]byte) (*coverage.Profile, error) {
		return nil, errors.New("inject parse failure: marker_abc")
	}

	err := run(context.Background(), []string{"--only", "ARITHMETIC_BASE", "-w", "1", "-o", filepath.Join(dir, "r.json"), "testmod"})
	if err == nil {
		t.Fatal("expected error from ParseBytes stub")
	}
	if !strings.Contains(err.Error(), "marker_abc") {
		t.Errorf("err lost the ParseBytes message; got: %v", err)
	}
}

// TestRunPreReadFilesErrorMessage kills BRANCH_IF on the discover.PreReadFiles
// err return. The wrap text is "pre-reading source files: ...".
func TestRunPreReadFilesErrorMessage(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	origRead := preReadFilesFunc
	defer func() { preReadFilesFunc = origRead }()
	preReadFilesFunc = func([]discover.Package, map[string]*discover.ParsedFile) (map[string][]byte, error) {
		return nil, errors.New("inject pre-read failure: marker_klm")
	}

	err := run(context.Background(), []string{"--only", "ARITHMETIC_BASE", "-w", "1", "-o", filepath.Join(dir, "r.json"), "testmod"})
	if err == nil {
		t.Fatal("expected error from PreReadFiles stub")
	}
	if !strings.Contains(err.Error(), "pre-reading source files") {
		t.Errorf("err should wrap with 'pre-reading source files'; got: %v — BRANCH_IF on the err-return strips the wrap", err)
	}
	if !strings.Contains(err.Error(), "marker_klm") {
		t.Errorf("err lost the PreReadFiles message; got: %v", err)
	}
}

// TestRunUnleashStripGuardSafeOnEmptyArgs kills EXPRESSION_REMOVE on the
// `len(args) > 0` operand and CONDITIONALS_BOUNDARY on the same `> 0`.
// Both mutations let `args[0]` be evaluated when args is empty, producing
// an out-of-bounds panic.
func TestRunUnleashStripGuardSafeOnEmptyArgs(t *testing.T) {
	dir := t.TempDir()
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("run([]) panicked: %v — guard on `len(args) > 0` was relaxed", r)
		}
	}()
	// Empty args: the unleash strip must short-circuit, not index args[0].
	// run() will fail later (no go.mod, etc.); we only care that the strip
	// guard didn't blow up.
	_ = run(context.Background(), []string{})
}

// TestRunMissingGoMod kills BRANCH_IF on the readModuleName error return
// in run(). The wrap text "reading go.mod" is what distinguishes the
// readModuleName failure from the downstream `go list` failure that fires
// when the err-return is elided — both contain "go.mod" verbatim, so the
// test must pin on the more specific prefix.
func TestRunMissingGoMod(t *testing.T) {
	dir := t.TempDir()
	// Create a Go file but no go.mod.
	if err := os.WriteFile(filepath.Join(dir, "x.go"),
		[]byte("package x\nfunc F() int { return 1 + 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)
	err := run(context.Background(), []string{"--dry-run", "."})
	requireExitCode(t, err, exitCodeRuntimeError)
	if !strings.Contains(err.Error(), "reading go.mod") {
		t.Errorf("error should be wrapped 'reading go.mod', got: %v — BRANCH_IF on the err-return lets the go.mod failure fall through to a `go list` error that also mentions go.mod", err)
	}
}

// TestRunResolvePackagesErrorMessage upgrades TestRunResolvePackagesError
// with an error-content assertion. The BRANCH_IF on the resolve err-return
// only surfaces if we observe that the returned error came from resolve,
// not from a later step that would also error.
func TestRunResolvePackagesErrorMessage(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"),
		[]byte("module testmod\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)
	err := run(context.Background(), []string{"--dry-run", "completely/nonexistent/package/xyz"})
	if err == nil {
		t.Fatal("expected error")
	}
	// resolvePackages wraps with "go list:" prefix. The downstream RunCoverage
	// would also error on the same package but with "coverage run failed:"
	// prefix, so pinning the prefix forces the test through the correct branch.
	if !strings.Contains(err.Error(), "go list") {
		t.Errorf("error should be wrapped with 'go list', got: %v — BRANCH_IF on the err-return lets the failure resurface from a later step", err)
	}
}

// TestRunGetwdError kills BRANCH_IF on the os.Getwd err return. Stub
// getwdFunc to fail; the wrap "getting working directory" is the
// distinguishing signature for this branch.
func TestRunGetwdError(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	origGetwd := getwdFunc
	defer func() { getwdFunc = origGetwd }()
	getwdFunc = func() (string, error) {
		return "", errors.New("inject getwd failure")
	}

	err := run(context.Background(), []string{"--only", "ARITHMETIC_BASE", "-w", "1", "-o", filepath.Join(dir, "r.json"), "testmod"})
	if err == nil {
		t.Fatal("expected error from Getwd stub")
	}
	if !strings.Contains(err.Error(), "getting working directory") {
		t.Errorf("error should be wrapped 'getting working directory', got: %v — BRANCH_IF on the err-return strips the wrap", err)
	}
}

// TestRunMkdirTempError kills BRANCH_IF on the os.MkdirTemp err return.
// We swap mkdirTempFunc rather than munging TMPDIR because TMPDIR also
// breaks `go list` (which runs before MkdirTemp), causing the test to
// fail at the wrong step.
func TestRunMkdirTempError(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	origMkdir := mkdirTempFunc
	defer func() { mkdirTempFunc = origMkdir }()
	mkdirTempFunc = func(string, string) (string, error) {
		return "", errors.New("inject mkdirtemp failure: marker_efg")
	}

	err := run(context.Background(), []string{"--only", "ARITHMETIC_BASE", "-w", "1", "-o", filepath.Join(dir, "r.json"), "testmod"})
	if err == nil {
		t.Fatal("expected error from MkdirTemp stub")
	}
	if !strings.Contains(err.Error(), "creating temp dir") {
		t.Errorf("error should be wrapped 'creating temp dir', got: %v — BRANCH_IF on the err-return strips the wrap", err)
	}
}

// TestRunDefaultsToRecursivePattern kills STATEMENT_REMOVE on the
// `packages = []string{"./..."}` default. We set up a project with a
// sub-package; the default `./...` finds both packages, while an empty
// pattern only resolves the cwd package. Asserting "done (2 packages)"
// pins the difference.
func TestRunDefaultsToRecursivePattern(t *testing.T) {
	dir := setupTinyProject(t)
	subDir := filepath.Join(dir, "sub")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "x.go"),
		[]byte("package sub\nfunc F() int { return 1 + 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "x_test.go"),
		[]byte("package sub\nimport \"testing\"\nfunc TestF(t *testing.T) { if F() != 3 { t.Fatal(\"\") } }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"--dry-run", "--only", "ARITHMETIC_BASE"})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "Resolving packages... done (2 packages)") {
		t.Errorf("expected 2 packages with default ./... pattern, got: %q — STATEMENT_REMOVE on the default-assignment leaves packages empty so only the cwd package resolves", out)
	}
}

// TestRunCoverageProfileParseError kills BRANCH_IF on the coverage.ParseFile
// error check. We force RunCoverage to succeed and write a profile, then
// nuke the profile right before ParseFile reads it. Achieved indirectly
// via coverpkg=nomatch (produces an empty profile that still parses) —
// the surest path is to swap the test by pointing tmpDir into a directory
// that gets removed; instead we trust that an empty/malformed profile
// parses successfully and rely on the fallthrough mutation surfacing
// further. Skipping this in favor of the broader pipeline test.
//
// Instead: assert that the success path's "Collecting coverage..." line
// pairs with "done (Xs)". The phaseDuration helper handles the ARITHMETIC
// mutation directly.
func TestPhaseDurationDisplay(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want time.Duration
	}{
		// Round-to-100ms boundary cases.
		{0, 0},
		{49 * time.Millisecond, 0},
		{50 * time.Millisecond, 100 * time.Millisecond},
		{234 * time.Millisecond, 200 * time.Millisecond},
		{1234 * time.Millisecond, 1200 * time.Millisecond},
	}
	for _, c := range cases {
		got := phaseDurationDisplay(c.in)
		if got != c.want {
			t.Errorf("phaseDurationDisplay(%v) = %v, want %v — ARITHMETIC mutation on `100*time.Millisecond` collapses the rounding", c.in, got, c.want)
		}
	}
}

// TestRunBuildTestMapWarningOnError kills BRANCH_IF / BRANCH_ELSE /
// STATEMENT_REMOVE / CONDITIONALS_NEGATION on the BuildTestMap error
// branch. We swap buildTestMapFunc to return an error and assert the
// stderr warning + the "skipped" PhaseDone line both appear.
func TestRunBuildTestMapWarningOnError(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	origBuild := buildTestMapFunc
	defer func() { buildTestMapFunc = origBuild }()
	buildTestMapFunc = func(context.Context, string, []string, coverage.BuildOptions) (*coverage.TestMap, error) {
		return nil, errors.New("inject build-test-map failure")
	}

	var out, errBuf bytes.Buffer
	origStdout := stdout
	origStderr := stderr
	stdout = &out
	stderr = &errBuf
	defer func() {
		stdout = origStdout
		stderr = origStderr
	}()

	err := run(context.Background(), []string{
		"--only", "ARITHMETIC_BASE",
		"-w", "1",
		"-o", filepath.Join(dir, "report.json"),
		"testmod",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(errBuf.String(), "warning: per-test coverage map failed") {
		t.Errorf("stderr missing warning; got: %q — BRANCH_IF / STATEMENT_REMOVE strip the diagnostic", errBuf.String())
	}
	if !strings.Contains(out.String(), "Building per-test coverage map... skipped") {
		t.Errorf("stdout missing 'skipped' PhaseDone; got: %q — CONDITIONALS_NEGATION on `err != nil` flips the branch", out.String())
	}
}

// TestRunBuildTestMapErrorStopsCrossPkgRun: with -coverpkg, a mutant's
// verdict rests on the suites of the packages whose tests link it, which
// only the map knows. Without it each mutant would run its own package
// alone, and one only an importer's tests kill would read LIVED: the run
// stops with the map's error instead of going on to report it.
func TestRunBuildTestMapErrorStopsCrossPkgRun(t *testing.T) {
	dir := setupTinyProject(t)
	t.Chdir(dir)

	origBuild := buildTestMapFunc
	defer func() { buildTestMapFunc = origBuild }()
	boom := errors.New("inject build-test-map failure")
	buildTestMapFunc = func(context.Context, string, []string, coverage.BuildOptions) (*coverage.TestMap, error) {
		return nil, boom
	}

	var out, errBuf bytes.Buffer
	origStdout := stdout
	origStderr := stderr
	stdout = &out
	stderr = &errBuf
	defer func() {
		stdout = origStdout
		stderr = origStderr
	}()

	reportPath := filepath.Join(dir, "report.json")
	err := run(context.Background(), []string{
		"--only", "ARITHMETIC_BASE",
		"--coverpkg", "testmod",
		"-w", "1",
		"-o", reportPath,
		"testmod",
	})
	if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "per-test coverage map: ") {
		t.Errorf("run = %v, want the map's error", err)
	}
	if _, serr := os.Stat(reportPath); !errors.Is(serr, os.ErrNotExist) {
		t.Errorf("report written after the map failed: %v", serr)
	}
}

// TestRunBuildTestMapWarnings: what the map lost while building without
// failing reaches stderr, each warning on its own line, and the phase
// still reads as done.
func TestRunBuildTestMapWarnings(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	origBuild := buildTestMapFunc
	defer func() { buildTestMapFunc = origBuild }()
	buildTestMapFunc = func(context.Context, string, []string, coverage.BuildOptions) (*coverage.TestMap, error) {
		return coverage.NewTestMapForTesting(coverage.TestMapFixture{Warnings: []string{"first lost", "second lost"}}), nil
	}

	var out, errBuf bytes.Buffer
	origStdout := stdout
	origStderr := stderr
	stdout = &out
	stderr = &errBuf
	defer func() {
		stdout = origStdout
		stderr = origStderr
	}()

	err := run(context.Background(), []string{
		"--only", "ARITHMETIC_BASE",
		"-w", "1",
		"-o", filepath.Join(dir, "report.json"),
		"testmod",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if want := "warning: per-test coverage map: first lost\nwarning: per-test coverage map: second lost\n"; !strings.Contains(errBuf.String(), want) {
		t.Errorf("stderr = %q, want it to contain %q", errBuf.String(), want)
	}
	if !strings.Contains(out.String(), "Building per-test coverage map... done") {
		t.Errorf("stdout missing 'done' PhaseDone; got: %q", out.String())
	}
}

// TestRunBuildTestMapInterrupted: an interrupt during the per-test map
// stops the run with the cancellation, rather than reading as a map
// failure and going on without one.
func TestRunBuildTestMapInterrupted(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	origBuild := buildTestMapFunc
	defer func() { buildTestMapFunc = origBuild }()
	buildTestMapFunc = func(context.Context, string, []string, coverage.BuildOptions) (*coverage.TestMap, error) {
		cancel()
		return nil, context.Canceled
	}

	var out, errBuf bytes.Buffer
	origStdout := stdout
	origStderr := stderr
	stdout = &out
	stderr = &errBuf
	defer func() {
		stdout = origStdout
		stderr = origStderr
	}()

	err := run(ctx, []string{
		"--only", "ARITHMETIC_BASE",
		"-w", "1",
		"-o", filepath.Join(dir, "report.json"),
		"testmod",
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("run = %v, want the cancellation", err)
	}
	if strings.Contains(errBuf.String(), "per-test coverage map failed") {
		t.Errorf("stderr reads as a map failure: %q", errBuf.String())
	}
}

// TestRunMutantsInterrupted: an interrupt during the mutant phase ends the
// run with the cancellation, as in every other phase, once the report of
// what was tested is written. A nil return would exit 0, with the threshold
// gates evaluated over only the mutants that ran.
func TestRunMutantsInterrupted(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	origBuild := buildTestMapFunc
	defer func() { buildTestMapFunc = origBuild }()
	// The interrupt lands as the map is done, so no worker starts a mutant.
	buildTestMapFunc = func(context.Context, string, []string, coverage.BuildOptions) (*coverage.TestMap, error) {
		cancel()
		return coverage.NewTestMapForTesting(coverage.TestMapFixture{}), nil
	}

	var out, errBuf bytes.Buffer
	origStdout := stdout
	origStderr := stderr
	stdout = &out
	stderr = &errBuf
	defer func() {
		stdout = origStdout
		stderr = origStderr
	}()

	reportPath := filepath.Join(dir, "report.json")
	err := run(ctx, []string{
		"--only", "ARITHMETIC_BASE",
		"-w", "1",
		"-o", reportPath,
		"testmod",
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("run = %v, want the cancellation", err)
	}
	r := loadReport(t, reportPath)
	if r.MutantsTotal == 0 || r.MutantsKilled+r.MutantsLived != 0 {
		t.Errorf("report: %d mutants, %d killed, %d lived; want the untested mutants reported and none with a verdict",
			r.MutantsTotal, r.MutantsKilled, r.MutantsLived)
	}
}

// TestRunBuildTestMapGetsTestTimeout pins that the per-test coverage runs
// are bounded by the suite ceiling (baseline × coefficient). A bare test
// binary has no timeout of its own, so dropping this would let a test that
// hangs when run alone block the coverage phase forever.
func TestRunBuildTestMapGetsTestTimeout(t *testing.T) {
	t.Setenv("GOMUTANTS_TEST_SHORT", "1")
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	origM := measureBaselineFunc
	defer func() { measureBaselineFunc = origM }()
	measureBaselineFunc = func(context.Context, string, []string, string, []string) (time.Duration, error) {
		return 3 * time.Second, nil
	}
	origBuild, origRoot := buildTestMapFunc, goRootFunc
	defer func() { buildTestMapFunc, goRootFunc = origBuild, origRoot }()
	var got coverage.BuildOptions
	buildTestMapFunc = func(_ context.Context, _ string, _ []string, opts coverage.BuildOptions) (*coverage.TestMap, error) {
		got = opts
		return nil, errors.New("stop after capturing options")
	}
	var rootDir string
	goRootFunc = func(_ context.Context, projectDir string) (string, error) {
		rootDir = projectDir
		return "/stub/goroot", nil
	}

	if _, err := captureOutput(t, func() error {
		return run(context.Background(), []string{
			"--only", "ARITHMETIC_BASE", "-w", "1", "--timeout-coefficient", "4", "--test-cpu", "1", "--test-flags=-count=1",
			"-o", filepath.Join(dir, "r.json"), "testmod",
		})
	}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got.TestTimeout != 12*time.Second {
		t.Errorf("BuildTestMap TestTimeout = %v, want 12s (3s baseline × coefficient 4)", got.TestTimeout)
	}
	if got.Workers != 1 || got.TmpDir == "" {
		t.Errorf("BuildTestMap options = %+v, want Workers 1 and a TmpDir", got)
	}
	if !slices.Equal(got.TestFlags, []string{"-cpu=1", "-short", "-count=1"}) {
		t.Errorf("BuildTestMap TestFlags = %q, want --test-cpu's -cpu, the runner's -short, then --test-flags", got.TestFlags)
	}
	if got.GOROOT != "/stub/goroot" {
		t.Errorf("BuildTestMap GOROOT = %q, want the one resolved for the project", got.GOROOT)
	}
	if wd, _ := os.Getwd(); rootDir != wd {
		t.Errorf("GOROOT resolved from %q, want the project directory %q, whose go.mod picks the toolchain", rootDir, wd)
	}
}

// TestRunGoRootError: a `go` that can't report its GOROOT stops the run
// before any phase that would run it, with the cause named.
func TestRunGoRootError(t *testing.T) {
	dir := setupTinyProject(t)
	t.Chdir(dir)
	stubSlowPhases(t)
	origRoot := goRootFunc
	t.Cleanup(func() { goRootFunc = origRoot })
	goRootFunc = func(context.Context, string) (string, error) {
		return "", errors.New("inject go env failure")
	}

	err := run(context.Background(), []string{"--only", "ARITHMETIC_BASE", "-w", "1", "-o", filepath.Join(dir, "r.json"), "testmod"})
	if err == nil || !strings.Contains(err.Error(), "resolving GOROOT: inject go env failure") {
		t.Errorf("run = %v, want the GOROOT failure, wrapped", err)
	}
}

// TestCoverageTestFlags: -cpu for --test-cpu, then -short when the runner
// adds it, go before the user's flags, as in the mutant runs' argument
// order.
func TestCoverageTestFlags(t *testing.T) {
	user := []string{"-count=1", "-args", "-x"}
	if got := coverageTestFlags(user, false, 0); !slices.Equal(got, user) {
		t.Errorf("short=false: %q, want %q", got, user)
	}
	if got := coverageTestFlags(user, true, 0); !slices.Equal(got, []string{"-short", "-count=1", "-args", "-x"}) {
		t.Errorf("short=true: %q, want -short prepended", got)
	}
	if got := coverageTestFlags(user, true, 2); !slices.Equal(got, []string{"-cpu=2", "-short", "-count=1", "-args", "-x"}) {
		t.Errorf("testCPU=2: %q, want -cpu=2 then -short prepended", got)
	}
}

// TestRunRechecksOrderDependentSurvivor is the end-to-end gate for a test
// that covers a line only after another test has run: TestCheck skips
// alone, so the map routes Max's mutants to TestWeak, which passes them.
// The re-check against the whole package runs TestCheck after TestSetup
// and kills them, where routing alone reported them LIVED.
func TestRunRechecksOrderDependentSurvivor(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"go.mod": "module testmod\n\ngo 1.26\n",
		"max.go": "package testmod\n\nfunc Max(a, b int) int {\n\tif a > b {\n\t\treturn a\n\t}\n\treturn b\n}\n",
		"max_test.go": "package testmod\n\nimport \"testing\"\n\nvar ready bool\n\n" +
			"func TestSetup(t *testing.T) { ready = true }\n\n" +
			"func TestWeak(t *testing.T) { _ = Max(2, 1) }\n\n" +
			"func TestCheck(t *testing.T) {\n\tif !ready {\n\t\tt.Skip(\"needs TestSetup\")\n\t}\n" +
			"\tif Max(2, 1) != 2 || Max(1, 2) != 2 {\n\t\tt.Fatal(\"max\")\n\t}\n}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	outPath := filepath.Join(dir, "r.json")
	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"--only", "CONDITIONALS_NEGATION", "-w", "1", "-o", outPath, "./..."})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("reading report: %v", err)
	}
	var r struct {
		MutantsKilled        int `json:"mutants_killed"`
		MutantsLived         int `json:"mutants_lived"`
		MutantsRechecked     int `json:"mutants_rechecked"`
		MutantsRecheckKilled int `json:"mutants_recheck_killed"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatalf("parsing report: %v", err)
	}
	if r.MutantsKilled != 1 || r.MutantsLived != 0 || r.MutantsRechecked != 1 || r.MutantsRecheckKilled != 1 {
		t.Errorf("report = %+v, want the one mutant killed by its re-check", r)
	}
	if !strings.Contains(out, "Re-checked:   1  (1 killed by tests the coverage map missed)") {
		t.Errorf("summary lacks the re-check line; got:\n%s", out)
	}
}

// TestRunGroupFailingTogetherLives is the end-to-end gate for covering
// tests that pass alone but fail together: TestBreak leaves state behind
// that fails TestUse unless TestReset runs in between. Both cover Max's
// condition, neither checks Max's result, so its mutant can't be killed.
// Routed to the two of them it read KILLED, as they fail with or without
// it; the map now drops them, and the whole package passes it.
func TestRunGroupFailingTogetherLives(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"go.mod": "module testmod\n\ngo 1.26\n",
		"max.go": "package testmod\n\nfunc Max(a, b int) int {\n\tif a > b {\n\t\treturn a\n\t}\n\treturn b\n}\n",
		"max_test.go": "package testmod\n\nimport \"testing\"\n\nvar broken bool\n\n" +
			"func TestBreak(t *testing.T) { broken = true; _ = Max(2, 1) }\n\n" +
			"func TestReset(t *testing.T) { broken = false }\n\n" +
			"func TestUse(t *testing.T) {\n\tif broken {\n\t\tt.Fatal(\"broken\")\n\t}\n\t_ = Max(1, 2)\n}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	outPath := filepath.Join(dir, "r.json")
	warnings, err := captureStderr(t, func() error {
		_, err := captureOutput(t, func() error {
			return run(context.Background(), []string{"--only", "CONDITIONALS_NEGATION", "-w", "1", "-o", outPath, "./..."})
		})
		return err
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("reading report: %v", err)
	}
	var r struct {
		MutantsKilled int `json:"mutants_killed"`
		MutantsLived  int `json:"mutants_lived"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatalf("parsing report: %v", err)
	}
	if r.MutantsKilled != 0 || r.MutantsLived != 1 {
		t.Errorf("report = %+v, want the one mutant LIVED", r)
	}
	if !strings.Contains(warnings, "first: testmod: TestBreak, TestUse") {
		t.Errorf("stderr lacks the failing group's warning; got:\n%s", warnings)
	}
}

// TestPendingLines keys the map's group check by the lines of the mutants
// still to be tested, in the map's own key format.
func TestPendingLines(t *testing.T) {
	got := pendingLines([]mutator.Mutant{
		{CoverageFile: "m/a.go", Line: 3, Status: mutator.StatusPending},
		{CoverageFile: "m/a.go", Line: 3, Status: mutator.StatusPending},
		{CoverageFile: "m/a.go", Line: 7, Status: mutator.StatusNotCovered},
		{CoverageFile: "m/b.go", Line: 9, Status: mutator.StatusPending},
	})
	want := map[coverage.LinePos]bool{{File: "m/a.go", Line: 3}: true, {File: "m/b.go", Line: 9}: true}
	if !maps.Equal(got, want) {
		t.Errorf("pendingLines = %v, want %v", got, want)
	}
	if got := pendingLines(nil); got == nil || len(got) != 0 {
		t.Errorf("pendingLines(nil) = %#v, want an empty, non-nil set: nil would check every line", got)
	}
}

// TestForeignSuitesByPkg verifies that testDeps is inverted over rDirs,
// skipping duplicates and self-dependencies.
func TestForeignSuitesByPkg(t *testing.T) {
	got := foreignSuitesByPkg(
		[]string{"/a", "/b", "/b", "/c"},
		map[string][]string{
			"/a": {"/a"},       // self-dep ignored
			"/b": {"/a", "/c"}, // /b's tests depend on /a and /c
			"/c": {"/a"},       // /c's tests depend on /a
		},
	)
	if !slices.Equal(got["/a"], []string{"/b", "/c"}) {
		t.Errorf("got[\"/a\"] = %v, want [/b /c]", got["/a"])
	}
	if !slices.Equal(got["/c"], []string{"/b"}) {
		t.Errorf("got[\"/c\"] = %v, want [/b]", got["/c"])
	}
	if len(got["/b"]) != 0 {
		t.Errorf("got[\"/b\"] = %v, want empty", got["/b"])
	}
}

// TestRunBuildTestMapDoneOnSuccess kills BRANCH_ELSE and STATEMENT_REMOVE
// on the success arm of the BuildTestMap branch — without "done" being
// printed, the user has no signal the per-test map is in use.
func TestRunBuildTestMapDoneOnSuccess(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{
			"--only", "ARITHMETIC_BASE",
			"-w", "1",
			"-o", filepath.Join(dir, "report.json"),
			"testmod",
		})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "Building per-test coverage map... done") {
		t.Errorf("output missing 'Building per-test coverage map... done'; got: %q", out)
	}
}

// TestRunPoolResultsApplied kills STATEMENT_REMOVE on the
// `mutants = pool.Run(...)` assignment. Without the assignment the
// returned mutants are still all Pending, so the report shows zero
// killed/lived/notViable counts — the asserted "Killed: 1" pin would
// fail.
func TestRunPoolResultsApplied(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{
			"--only", "ARITHMETIC_BASE",
			"-w", "1",
			"-o", filepath.Join(dir, "report.json"),
			"testmod",
		})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	// Tiny project has exactly one ARITHMETIC_BASE mutant on `+`.
	// The mutated `+`→`-` makes TestAdd fail, so it should be killed.
	if !strings.Contains(out, "Killed:       1") {
		t.Errorf("output missing 'Killed:       1'; got: %q — STATEMENT_REMOVE on `mutants = pool.Run(...)` drops the result assignment", out)
	}
}

// TestRunWriteJSONError kills BRANCH_IF on the report.WriteJSON error
// return. We point --output at a path that can't be created (a directory)
// so WriteJSON fails; the original wraps the error, the mutant lets it
// fall through silently and `run` returns nil.
func TestRunWriteJSONError(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	// Make `report.json` a directory so WriteJSON's open fails.
	badPath := filepath.Join(dir, "report.json")
	if err := os.Mkdir(badPath, 0o755); err != nil {
		t.Fatal(err)
	}

	err := run(context.Background(), []string{
		"--only", "ARITHMETIC_BASE",
		"-w", "1",
		"-o", badPath,
		"testmod",
	})
	if err == nil {
		t.Fatal("expected WriteJSON error when output path is a directory")
	}
	if !strings.Contains(err.Error(), "writing report") && !strings.Contains(err.Error(), "report") {
		t.Errorf("error should wrap WriteJSON failure, got: %v", err)
	}
}

// TestReadModuleNameWrappedReadError upgrades TestReadModuleNameMissing
// with an error-message check that locks down BRANCH_IF on the ReadFile
// err return inside readModuleName.
func TestReadModuleNameWrappedReadError(t *testing.T) {
	_, err := readModuleName("/definitely/not/a/real/dir/xyz")
	if err == nil {
		t.Fatal("expected error reading nonexistent go.mod")
	}
	if !strings.Contains(err.Error(), "reading go.mod") {
		t.Errorf("error should wrap with 'reading go.mod', got: %v — BRANCH_IF on the read-error return elides the wrap", err)
	}
}

// TestReadModuleNameBlankLines kills EXPRESSION_REMOVE on the
// `len(fields) >= 2 && fields[0] == "module"` guard. The left operand is
// what guards `fields[0]` from indexing an empty slice. We feed a go.mod
// with leading blank/whitespace lines so the loop encounters
// strings.Fields output of length 0; the original short-circuits, the
// mutant panics on fields[0].
func TestReadModuleNameBlankLines(t *testing.T) {
	dir := t.TempDir()
	// Blank line, then whitespace-only, then the module directive.
	goMod := "\n   \nmodule example.com/m\n\ngo 1.26\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("readModuleName panicked on blank lines: %v — EXPRESSION_REMOVE on the len-check guard relaxed it", r)
		}
	}()
	got, err := readModuleName(dir)
	if err != nil {
		t.Fatalf("readModuleName: %v", err)
	}
	if got != "example.com/m" {
		t.Errorf("got %q, want example.com/m", got)
	}
}

// TestReadModuleNameScannerError pins the `sc.Err()` propagation: a
// pre-`module` line longer than bufio.Scanner's 64 KiB cap surfaces as a
// "scanning go.mod" error instead of the misleading "module name not
// found". Without the sc.Err() check, this test fails with the wrong
// error message.
func TestReadModuleNameScannerError(t *testing.T) {
	dir := t.TempDir()
	// 70 KiB single line ahead of `module …` → bufio.ErrTooLong on the
	// first Scan; module directive never reached.
	long := strings.Repeat("x", 70*1024)
	goMod := "// " + long + "\nmodule example.com/m\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := readModuleName(dir)
	if err == nil {
		t.Fatal("expected error for too-long line, got nil")
	}
	if !strings.Contains(err.Error(), "scanning go.mod") {
		t.Errorf("expected scanner-error wrapping, got: %v", err)
	}
}

// TestRun_CoverageCacheHit_SkipsRunCoverage stubs runCoverageFunc to
// fail; the only way `run` succeeds is if the cached coverage profile
// short-circuits the call. We pre-seed the cache by running once with
// --cache enabled (real runCoverageFunc), then swap in a poisoned stub
// for the second run.
func TestRun_CoverageCacheHit_SkipsRunCoverage(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(orig)

	cachePath := filepath.Join(dir, ".gomutants-cache.json")
	args := []string{
		"--only", "ARITHMETIC_BASE",
		"-w", "1",
		"-o", filepath.Join(dir, "r.json"),
		"--cache", cachePath,
		"testmod",
	}

	// First run: real runCoverageFunc populates the cache.
	if _, err := captureOutput(t, func() error { return run(context.Background(), args) }); err != nil {
		t.Fatalf("first run: %v", err)
	}

	// Sanity-check: cache file exists and has a coverage profile in it.
	cacheBytes, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}
	if !strings.Contains(string(cacheBytes), `"coverage_key":`) {
		t.Fatalf("cache missing coverage_key after first run: %s", cacheBytes)
	}

	// Second run: neither runCoverageFunc nor buildTestMapFunc should be called
	// when the coverage profile and all mutants hit the cache.
	origRC := runCoverageFunc
	defer func() { runCoverageFunc = origRC }()
	runCoverageFunc = func(context.Context, string, []string, string, string, string, []string) (string, error) {
		return "", errors.New("runCoverageFunc must NOT be called on a cache hit")
	}
	origBTM := buildTestMapFunc
	defer func() { buildTestMapFunc = origBTM }()
	buildTestMapFunc = func(context.Context, string, []string, coverage.BuildOptions) (*coverage.TestMap, error) {
		return nil, errors.New("buildTestMapFunc must NOT be called on a 100% warm cache run")
	}

	out, err := captureOutput(t, func() error { return run(context.Background(), args) })
	if err != nil {
		t.Fatalf("second run: %v\noutput: %s", err, out)
	}
	if !strings.Contains(out, "cached") {
		t.Errorf("second-run output should show 'cached' suffix on coverage phase; got: %s", out)
	}
}

// TestRun_CoverageCacheMiss_RunsCoverage seeds the cache with a stale
// CoverageKey, then runs gomutants. The stub captures whether
// runCoverageFunc was invoked — the miss path must invoke it.
func TestRun_CoverageCacheMiss_RunsCoverage(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(orig)

	cachePath := filepath.Join(dir, ".gomutants-cache.json")
	args := []string{
		"--only", "ARITHMETIC_BASE",
		"-w", "1",
		"-o", filepath.Join(dir, "r.json"),
		"--cache", cachePath,
		"testmod",
	}

	// First seed: a hand-written cache file with a *wrong* CoverageKey
	// but a syntactically valid (yet content-wrong) cached profile. The
	// key mismatch should force a fresh coverage run; if the key check
	// were missing or inverted, the stale profile would be used and
	// FilterByCoverage would mark every mutant NOT_COVERED, producing
	// "0 to test" — which would still pass run() but with wrong stats.
	// We detect the miss by stubbing runCoverageFunc to set a flag.
	called := false
	origRC := runCoverageFunc
	defer func() { runCoverageFunc = origRC }()
	runCoverageFunc = func(ctx context.Context, projectDir string, packages []string, coverPkg, tags, tmpDir string, testFlags []string) (string, error) {
		called = true
		return origRC(ctx, projectDir, packages, coverPkg, tags, tmpDir, testFlags)
	}

	// Pin the toolchain string so the hand-written cache below passes the
	// metadata gate (otherwise the whole cache is discarded on go_toolchain
	// mismatch and the coverage_key check this test targets never runs).
	origGV := goVersionFunc
	defer func() { goVersionFunc = origGV }()
	goVersionFunc = func(context.Context) string { return "go-test-toolchain" }

	staleCache := `{"schema_version":` + strconv.Itoa(cache.SchemaVersion) +
		`,"go_module":"testmod","tool_version":"` + cacheToolVersion() +
		`","go_toolchain":"go-test-toolchain","coverage_key":"definitelywrongkey","coverage_profile":"mode: set\n","entries":[]}`
	if err := os.WriteFile(cachePath, []byte(staleCache), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := captureOutput(t, func() error { return run(context.Background(), args) }); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !called {
		t.Fatal("runCoverageFunc not called despite stale coverage_key — cache key check is missing or inverted")
	}

	// And: the rewritten cache should contain a non-stale coverage_key.
	cacheBytes, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}
	if strings.Contains(string(cacheBytes), "definitelywrongkey") {
		t.Errorf("stale coverage_key was not overwritten after miss: %s", cacheBytes)
	}
}

// TestRun_CacheOff_NeverWritesCoverageFields confirms the disabled
// path: with --cache=off, runCoverageFunc is called every time and no
// cache file is created.
func TestRun_CacheOff_NeverWritesCoverageFields(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(orig)

	cachePath := filepath.Join(dir, ".gomutants-cache.json")
	args := []string{
		"--only", "ARITHMETIC_BASE",
		"-w", "1",
		"-o", filepath.Join(dir, "r.json"),
		"--cache", "off",
		"testmod",
	}

	if _, err := captureOutput(t, func() error { return run(context.Background(), args) }); err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, err := os.Stat(cachePath); !os.IsNotExist(err) {
		t.Errorf("cache file unexpectedly created with --cache=off: stat err=%v", err)
	}
}

// TestRunCheckpointInterval exercises mid-run cache checkpointing without
// a real kill. cacheSaveFunc is the only caller-visible cache write, so
// swapping it for a counter observes every checkpoint. With
// --checkpoint-interval=1ns every onResult callback checkpoints (the
// throttle window is always elapsed), so the cache is saved once per
// tested mutant plus once more for the final forced flush. With
// --checkpoint-interval=0 periodic checkpointing is off and only the
// final flush writes the cache — exactly the pre-checkpointing behavior.
func TestRunCheckpointInterval(t *testing.T) {
	countSaves := func(t *testing.T, intervalArg string) int {
		t.Helper()
		dir := setupTinyProject(t)
		t.Chdir(dir)

		var saves int
		var profilePresent []bool
		origSave := cacheSaveFunc
		defer func() { cacheSaveFunc = origSave }()
		cacheSaveFunc = func(c *cache.Cache, path string) error {
			saves++
			profilePresent = append(profilePresent, c.CoverageProfile != "")
			return origSave(c, path)
		}

		args := []string{
			"--only", "ARITHMETIC_BASE",
			"-w", "1",
			"-o", filepath.Join(dir, "r.json"),
			"--cache", filepath.Join(dir, ".gomutants-cache.json"),
			"--checkpoint-interval", intervalArg,
			"testmod",
		}
		if _, err := captureOutput(t, func() error { return run(context.Background(), args) }); err != nil {
			t.Fatalf("run: %v", err)
		}
		// Mid-run checkpoints must not serialize CoverageProfile; only the final flush stamps it.
		for i, hasProf := range profilePresent[:len(profilePresent)-1] {
			if hasProf {
				t.Errorf("interval=%s checkpoint %d serialized CoverageProfile mid-run", intervalArg, i)
			}
		}
		if len(profilePresent) > 0 && !profilePresent[len(profilePresent)-1] {
			t.Errorf("interval=%s final flush missing CoverageProfile", intervalArg)
		}
		return saves
	}

	// 1ns: every onResult checkpoints, plus one final forced flush.
	if got := countSaves(t, "1ns"); got < 2 {
		t.Errorf("--checkpoint-interval=1ns: %d cache saves, want >= 2 (periodic + final flush)", got)
	}

	// 0: periodic checkpointing disabled; only the final flush writes.
	if got := countSaves(t, "0"); got != 1 {
		t.Errorf("--checkpoint-interval=0: %d cache saves, want exactly 1 (final flush only)", got)
	}
}

// setupTinyProject creates a minimal Go project with one TestAdd that
// kills the ARITHMETIC_BASE mutation on `+`. Used by tests that want a
// cheap full-pipeline run.
func setupTinyProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// writeLoggingModule creates a module whose only interesting arithmetic
// appears twice: once inside a log.Printf call, once outside it. Every
// --exclude-calls test below turns on the same distinction — what the
// filter drops versus what it must leave alone.
func writeLoggingModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module testmod\n\ngo 1.26\n",
		"ratio.go": "package testmod\n\nimport \"log\"\n\n" +
			"func Ratio(done, total int) int {\n" +
			"\tlog.Printf(\"progress %d%%\", done*100/total)\n" +
			"\treturn done * 100 / total\n}\n",
		"ratio_test.go": "package testmod\n\nimport \"testing\"\n\n" +
			"func TestRatio(t *testing.T) {\n\tif Ratio(1, 2) != 50 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestRunExcludeCallsDefaultsSuppressLogArithmetic pins the out-of-the-box
// behaviour the feature exists for: with no configuration at all, mutants
// inside a stdlib logging call are gone, and the identical arithmetic one
// line below is untouched.
func TestRunExcludeCallsDefaultsSuppressLogArithmetic(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess-spawning test in short mode (self-mutation guard)")
	}
	dir := writeLoggingModule(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"--dry-run", "-w", "1", "testmod"})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if strings.Contains(out, "ratio.go:6:") {
		t.Errorf("mutants inside the log.Printf call should be suppressed by default; got:\n%s", out)
	}
	if !strings.Contains(out, "ratio.go:7:") {
		t.Errorf("arithmetic outside the log call must survive; got:\n%s", out)
	}
}

// TestRunExcludeCallsDefaultsOff pins the escape hatch: with the built-in
// set switched off and no user list, nothing is suppressed.
func TestRunExcludeCallsDefaultsOff(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess-spawning test in short mode (self-mutation guard)")
	}
	dir := writeLoggingModule(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"--dry-run", "--exclude-calls-defaults=false", "-w", "1", "testmod"})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "ratio.go:6:") {
		t.Errorf("--exclude-calls-defaults=false must leave log-call mutants in place; got:\n%s", out)
	}
}

// TestRunExcludeCallsFlagExtendsDefaults pins that a CLI list adds to the
// built-ins rather than replacing them: the user pattern reaches a call
// the defaults don't cover, and log.Printf stays covered.
func TestRunExcludeCallsFlagExtendsDefaults(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess-spawning test in short mode (self-mutation guard)")
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module testmod\n\ngo 1.26\n",
		"ratio.go": "package testmod\n\nimport \"log\"\n\n" +
			"func metric(name string, v int) {}\n\n" +
			"func Ratio(done, total int) int {\n" +
			"\tlog.Printf(\"progress %d%%\", done*100/total)\n" +
			"\tmetric(\"ratio\", done*100/total)\n" +
			"\treturn done * 100 / total\n}\n",
		"ratio_test.go": "package testmod\n\nimport \"testing\"\n\n" +
			"func TestRatio(t *testing.T) {\n\tif Ratio(1, 2) != 50 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{"--dry-run", "--exclude-calls", "metric", "-w", "1", "testmod"})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if strings.Contains(out, "ratio.go:8:") {
		t.Errorf("the built-in log.Print* entry must still apply alongside a user list; got:\n%s", out)
	}
	if strings.Contains(out, "ratio.go:9:") {
		t.Errorf("the user's metric pattern should suppress its call; got:\n%s", out)
	}
	if !strings.Contains(out, "ratio.go:10:") {
		t.Errorf("arithmetic outside any excluded call must survive; got:\n%s", out)
	}
}

// TestRunRejectsMatchAllExcludeCalls pins the fail-fast: a pattern that
// would suppress everything is rejected before any go test runs, and the
// message names the flag.
func TestRunRejectsMatchAllExcludeCalls(t *testing.T) {
	dir := writeLoggingModule(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	err := run(context.Background(), []string{"--exclude-calls", "*", "testmod"})
	requireExitCode(t, err, exitCodeUsageError)
	if !strings.Contains(err.Error(), "--exclude-calls") {
		t.Errorf("error should name the flag, got: %v", err)
	}
}

// TestRunExcludeCallsReportsBreakdown pins the reporting contract end to
// end: call-suppressed mutants land in the shared mutants_suppressed
// bucket, are broken out under mutants_suppressed_by_calls, and are
// labelled by source on the summary line.
func TestRunExcludeCallsReportsBreakdown(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess-spawning test in short mode (self-mutation guard)")
	}
	dir := writeLoggingModule(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	outPath := filepath.Join(dir, "report.json")
	out, err := captureOutput(t, func() error {
		return run(context.Background(), []string{
			"--only", "ARITHMETIC_BASE", "-w", "1", "-o", outPath, "testmod",
		})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "Suppressed:   2  (exclude-calls)") {
		t.Errorf("summary should attribute the suppressions to exclude-calls; got:\n%s", out)
	}

	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("reading report: %v", err)
	}
	var r struct {
		MutantsTotal             int `json:"mutants_total"`
		MutantsSuppressed        int `json:"mutants_suppressed"`
		MutantsSuppressedByCalls int `json:"mutants_suppressed_by_calls"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatalf("parsing report: %v", err)
	}
	if r.MutantsSuppressed != 2 {
		t.Errorf("mutants_suppressed=%d, want 2", r.MutantsSuppressed)
	}
	if r.MutantsSuppressedByCalls != 2 {
		t.Errorf("mutants_suppressed_by_calls=%d, want 2", r.MutantsSuppressedByCalls)
	}
	if r.MutantsTotal != 2 {
		t.Errorf("mutants_total=%d, want 2 (suppressed mutants leave every other count)", r.MutantsTotal)
	}
}

// TestRunRejectsInvalidExcludeCallsDefaults pins the BoolFunc parse path:
// a non-boolean value must fail with the flag named, not be silently
// treated as "off".
func TestRunRejectsInvalidExcludeCallsDefaults(t *testing.T) {
	_, err := captureStderr(t, func() error {
		return run(context.Background(), []string{"--exclude-calls-defaults=maybe"})
	})
	requireExitCode(t, err, exitCodeUsageError)
	if !strings.Contains(err.Error(), "exclude-calls-defaults") {
		t.Errorf("error should name the flag, got: %v", err)
	}
}

// runOneMutant runs gomutants over the testmod module in dir (the working
// directory), on ARITHMETIC_BASE alone with one worker and no cache,
// narrowed by --run-mutant-id to id.
func runOneMutant(dir, id string, extra ...string) error {
	args := []string{
		"--only", "ARITHMETIC_BASE",
		"--run-mutant-id", id,
		"-w", "1", "--cache=off",
		"-o", filepath.Join(dir, "report.json"),
	}
	return run(context.Background(), append(append(args, extra...), "testmod"))
}

// stubSlowPhases makes coverage and the baseline fail with a marker error,
// for tests pinning that a diagnosis comes before either one runs.
func stubSlowPhases(t *testing.T) {
	t.Helper()
	origCov, origM := runCoverageFunc, measureBaselineFunc
	t.Cleanup(func() { runCoverageFunc, measureBaselineFunc = origCov, origM })
	runCoverageFunc = func(context.Context, string, []string, string, string, string, []string) (string, error) {
		return "", errors.New("coverage ran: marker_cov")
	}
	measureBaselineFunc = func(context.Context, string, []string, string, []string) (time.Duration, error) {
		return 0, errors.New("baseline ran: marker_base")
	}
}

// editDuringBaseline runs the real baseline, then overwrites path with src:
// an edit saved while the baseline runs. The returned flag reports whether
// the baseline was reached.
func editDuringBaseline(t *testing.T, path, src string) *bool {
	t.Helper()
	origM := measureBaselineFunc
	t.Cleanup(func() { measureBaselineFunc = origM })
	ran := new(bool)
	measureBaselineFunc = func(ctx context.Context, projectDir string, packages []string, tags string, testFlags []string) (time.Duration, error) {
		*ran = true
		d, err := origM(ctx, projectDir, packages, tags, testFlags)
		if werr := os.WriteFile(path, []byte(src), 0o644); werr != nil {
			t.Fatal(werr)
		}
		return d, err
	}
	return ran
}

func TestRunUnknownMutantIDIsUsageError(t *testing.T) {
	dir := setupTinyProject(t)
	t.Chdir(dir)

	err := runOneMutant(dir, "no/such/file.go:Nope:ARITHMETIC_BASE#1")
	// Exit 2, not 1: naming a mutant that doesn't exist is a bad
	// invocation, in the same class as an unknown flag.
	requireExitCode(t, err, exitCodeUsageError)
	if !strings.Contains(err.Error(), "no mutant matches") {
		t.Errorf("error should explain the id matched nothing, got: %v", err)
	}
	// The file segment names nothing, so no file was even parsed.
	if !strings.Contains(err.Error(), "no source file in the resolved packages") {
		t.Errorf("error should say no file matched the id's path, got: %v", err)
	}
}

// TestRunUnknownMutantIDInKnownFileIsUsageError: the file exists, so the
// early check parses it, but nothing in it carries the id.
func TestRunUnknownMutantIDInKnownFileIsUsageError(t *testing.T) {
	dir := setupTinyProject(t)
	t.Chdir(dir)

	err := runOneMutant(dir, "add.go:Nope:ARITHMETIC_BASE#1")
	requireExitCode(t, err, exitCodeUsageError)
	want := `no mutant matches --run-mutant-id "add.go:Nope:ARITHMETIC_BASE#1" among the 1 discovered in the files its path could name; check --only/--disable and that the id came from a report for this revision`
	if !strings.HasPrefix(err.Error(), want) {
		t.Errorf("error = %q, want prefix %q", err.Error(), want)
	}
}

func TestRunAmbiguousMutantIDIsUsageError(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	// setupTinyProject's Add has one `+`, so widen the mutator set to get
	// several mutants under one file prefix.
	err := run(context.Background(), []string{
		"--run-mutant-id", "add.go:",
		"-w", "1",
		"-o", filepath.Join(dir, "report.json"),
		"testmod",
	})
	requireExitCode(t, err, exitCodeUsageError)
	if !strings.Contains(err.Error(), "ambiguous") {
		t.Errorf("error should report the prefix as ambiguous, got: %v", err)
	}
}

// TestRunMutantIDResolvesBeforeCoverage pins the *placement* of the id
// resolution: it happens on the discovered set right after packages are
// resolved, so a typo costs nothing. Both slow phases are stubbed to fail;
// if resolution moved back below them, one of those markers would surface
// instead of the usage error.
func TestRunMutantIDResolvesBeforeCoverage(t *testing.T) {
	dir := setupTinyProject(t)
	t.Chdir(dir)
	stubSlowPhases(t)

	err := runOneMutant(dir, "add.go:Nope:ARITHMETIC_BASE#1")
	requireExitCode(t, err, exitCodeUsageError)
	if !strings.Contains(err.Error(), "no mutant matches") {
		t.Errorf("an unknown id must be diagnosed before the coverage and baseline runs, got: %v", err)
	}
}

// TestRunMutantIDResolvesAgainAfterBaseline: the early check's parse must
// not be what the run patches. An edit saved while coverage or the
// baseline runs has to be seen, or the overlay would patch stale bytes
// into a package whose other files and TCE reference build come from disk.
func TestRunMutantIDResolvesAgainAfterBaseline(t *testing.T) {
	dir := setupTinyProject(t)
	t.Chdir(dir)
	// Drop the only arithmetic, so the id no longer names anything.
	baselineRan := editDuringBaseline(t, filepath.Join(dir, "add.go"),
		"package testmod\n\nfunc Add(a, b int) int {\n\treturn a\n}\n")

	err := runOneMutant(dir, "add.go:Add:ARITHMETIC_BASE")
	if !*baselineRan {
		t.Fatalf("the id must resolve before the edit, so the run reaches the baseline; got: %v", err)
	}
	// Exit 1, not 2: the early check accepted the id, so the command line
	// is fine and running again is the fix.
	requireExitCode(t, err, exitCodeRuntimeError)
	if !strings.Contains(err.Error(), "no mutant matches") {
		t.Errorf("the id must be resolved again against the source as it is after the baseline, got: %v", err)
	}
}

// TestRunMutantIDRetargetedDuringBaselineIsError: an edit saved during the
// baseline can leave the id valid but pointing elsewhere. Here a new `+`
// above the original one takes ordinal #1, so the same full id now names
// the newcomer; the run must refuse rather than measure it.
func TestRunMutantIDRetargetedDuringBaselineIsError(t *testing.T) {
	dir := setupTinyProject(t)
	t.Chdir(dir)
	editDuringBaseline(t, filepath.Join(dir, "add.go"),
		"package testmod\n\nfunc Add(a, b int) int {\n\tb = b + 0\n\treturn a + b\n}\n")

	err := runOneMutant(dir, "add.go:Add:ARITHMETIC_BASE#1")
	requireExitCode(t, err, exitCodeRuntimeError)
	want := `--run-mutant-id "add.go:Add:ARITHMETIC_BASE#1" named add.go:Add:ARITHMETIC_BASE#1 at add.go:4:11 before the baseline but add.go:Add:ARITHMETIC_BASE#1 at add.go:4:8 after it; the source changed during the run, run again`
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
}

// TestCheckSameRunTarget pins every field the comparison reads: each one
// alone, changed, must fail the check.
func TestCheckSameRunTarget(t *testing.T) {
	early := mutator.Mutant{StableID: "a.go:F:ARITHMETIC_BASE#1", RelFile: "a.go", Line: 4, Col: 11, Original: "+"}
	mr := &mutationRun{earlyTarget: early}
	if err := mr.checkSameRunTarget(early); err != nil {
		t.Fatalf("same mutant rejected: %v", err)
	}
	for name, edit := range map[string]func(*mutator.Mutant){
		"stable id": func(m *mutator.Mutant) { m.StableID = "a.go:F:ARITHMETIC_BASE#2" },
		"line":      func(m *mutator.Mutant) { m.Line = 5 },
		"col":       func(m *mutator.Mutant) { m.Col = 8 },
		"original":  func(m *mutator.Mutant) { m.Original = "-" },
	} {
		t.Run(name, func(t *testing.T) {
			m := early
			edit(&m)
			if err := mr.checkSameRunTarget(m); err == nil {
				t.Errorf("a different %s was accepted as the same target", name)
			}
		})
	}
}

// TestRunMutantIDRejectsDryRun: --dry-run returns before anything is
// compiled or tested, so the pair would exit 0 for a mutant that was never
// measured — which a script reads as a kill.
func TestRunMutantIDRejectsDryRun(t *testing.T) {
	err := run(context.Background(), []string{
		"--run-mutant-id", "add.go:Add:ARITHMETIC_BASE#1",
		"--dry-run",
		"testmod",
	})
	requireExitCode(t, err, exitCodeUsageError)
	want := "--run-mutant-id cannot be used with --dry-run: a dry run tests nothing, so there is no verdict to report"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
}

// TestRunMutantIDRejectsDryRunFromYAML pins the guard's placement after
// ApplyFlags: dry-run is a config-file key with no CLI way to turn it back
// off, so a committed `dry-run: true` is exactly the case the caller cannot
// see. Hoisting the check above the merge would pass this project through.
func TestRunMutantIDRejectsDryRunFromYAML(t *testing.T) {
	dir := setupTinyProject(t)
	cfgPath := filepath.Join(dir, ".gomutants.yml")
	if err := os.WriteFile(cfgPath, []byte("dry-run: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := run(context.Background(), []string{
		"--config", cfgPath,
		"--run-mutant-id", "add.go:Add:ARITHMETIC_BASE#1",
		"testmod",
	})
	requireExitCode(t, err, exitCodeUsageError)
	want := "--run-mutant-id cannot be used with --dry-run: a dry run tests nothing, so there is no verdict to report"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
}

func TestRunMutantIDNarrowsToOneMutant(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	// First a full run, to learn a real id from the report rather than
	// hard-coding one the anchoring scheme might later change.
	full := filepath.Join(dir, "full.json")
	if err := run(context.Background(), []string{
		"--only", "ARITHMETIC_BASE", "-w", "1", "--cache=off", "-o", full, "testmod",
	}); err != nil {
		t.Fatalf("full run: %v", err)
	}
	r := loadReport(t, full)
	if len(r.Files) == 0 || len(r.Files[0].Mutations) == 0 {
		t.Fatalf("full run produced no mutations: %+v", r.Files)
	}
	id := r.Files[0].Mutations[0].ID

	one := filepath.Join(dir, "one.json")
	if err := run(context.Background(), []string{
		"--only", "ARITHMETIC_BASE", "-w", "1", "--cache=off",
		"--run-mutant-id", id, "-o", one, "testmod",
	}); err != nil {
		t.Fatalf("single-mutant run: %v", err)
	}

	got := loadReport(t, one)
	total := 0
	for _, f := range got.Files {
		total += len(f.Mutations)
	}
	if total != 1 {
		t.Fatalf("single-mutant run reported %d mutations, want 1", total)
	}
	if got.Files[0].Mutations[0].ID != id {
		t.Errorf("reported id=%q, want %q", got.Files[0].Mutations[0].ID, id)
	}
	if got.MutantsTotal != 1 {
		t.Errorf("MutantsTotal=%d, want 1", got.MutantsTotal)
	}
}

func TestRunMutantIDBypassesCache(t *testing.T) {
	dir := setupTinyProject(t)
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	cachePath := filepath.Join(dir, "cache.json")
	full := filepath.Join(dir, "full.json")
	if err := run(context.Background(), []string{
		"--only", "ARITHMETIC_BASE", "-w", "1", "--cache", cachePath, "-o", full, "testmod",
	}); err != nil {
		t.Fatalf("warming run: %v", err)
	}
	id := loadReport(t, full).Files[0].Mutations[0].ID

	// Same source, warm cache: an ordinary re-run would replay the stored
	// verdict. --run-mutant-id must measure it again instead, or the
	// write-a-test/did-it-die loop would report stale results.
	one := filepath.Join(dir, "one.json")
	if err := run(context.Background(), []string{
		"--only", "ARITHMETIC_BASE", "-w", "1", "--cache", cachePath,
		"--run-mutant-id", id, "-o", one, "testmod",
	}); err != nil {
		t.Fatalf("single-mutant run: %v", err)
	}

	got := loadReport(t, one)
	if got.MutantsCached != 0 {
		t.Errorf("MutantsCached=%d, want 0 — --run-mutant-id must skip the cache lookup", got.MutantsCached)
	}
	if got.MutantsTotal != 1 {
		t.Fatalf("MutantsTotal=%d, want 1", got.MutantsTotal)
	}
	if got.MutantsKilled+got.MutantsLived != 1 {
		t.Errorf("the mutant should have a fresh verdict, got killed=%d lived=%d",
			got.MutantsKilled, got.MutantsLived)
	}
}

// writeModuleWithFiles creates a module rooted at a temp dir from the
// given file map, with go.mod written for the caller.
func writeModuleWithFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module testmod\n\ngo 1.26\n"
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestRunMutantIDOutsideChangedSinceFailsBeforeCoverage: a target on no
// changed line is as untestable as a suppressed one, and git can say so
// without coverage.
func TestRunMutantIDOutsideChangedSinceFailsBeforeCoverage(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := setupTinyProject(t)
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "."},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_CONFIG_NOSYSTEM=1",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	t.Chdir(dir)
	stubSlowPhases(t)

	err := runOneMutant(dir, "add.go:Add:ARITHMETIC_BASE#1", "--changed-since", "HEAD")
	requireExitCode(t, err, exitCodeUsageError)
	want := `the mutant matching --run-mutant-id "add.go:Add:ARITHMETIC_BASE#1" is not on any line changed since "HEAD"`
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
}

// TestRunMutantIDSuppressedDuringBaselineIsError: the early check passed,
// then a directive was added while the baseline ran. The filters after the
// baseline must still catch it, or the run would test nothing and exit 0.
// The command line was accepted, so it is a runtime error, not a usage one.
func TestRunMutantIDSuppressedDuringBaselineIsError(t *testing.T) {
	dir := setupTinyProject(t)
	t.Chdir(dir)
	editDuringBaseline(t, filepath.Join(dir, "add.go"),
		"package testmod\n\nfunc Add(a, b int) int {\n\treturn a + b // gomutants:disable reason=\"later\"\n}\n")

	err := runOneMutant(dir, "add.go:Add:ARITHMETIC_BASE#1")
	requireExitCode(t, err, exitCodeRuntimeError)
	want := `the mutant matching --run-mutant-id "add.go:Add:ARITHMETIC_BASE#1" is suppressed at add.go:4 (later)`
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
}

// TestRunMutantIDSuppressedPrintsDirectiveWarnings: the early check holds
// its warnings back for discoverMutants to print, but when the check
// itself fails, discoverMutants never runs. The warning for the misspelled
// name must still appear, once.
func TestRunMutantIDSuppressedPrintsDirectiveWarnings(t *testing.T) {
	dir := writeModuleWithFiles(t, map[string]string{
		"add.go": "package testmod\n\nfunc Add(a, b int) int {\n" +
			"\treturn a + b // gomutants:disable ARITHMETIC_BASE,ARITHMETC reason=\"x\"\n}\n",
	})
	t.Chdir(dir)
	stubSlowPhases(t)

	out, err := captureStderr(t, func() error {
		return runOneMutant(dir, "add.go:Add:ARITHMETIC_BASE#1")
	})
	requireExitCode(t, err, exitCodeUsageError)
	if n := strings.Count(out, `"ARITHMETC"`); n != 1 {
		t.Errorf("the unknown-mutator warning appeared %d times, want 1; stderr:\n%s", n, out)
	}
}

// TestRunMutantIDPrintsDirectiveWarningsOnce: on a run the early check
// lets through, the same files are parsed and filtered twice. Their
// warnings must not be printed twice.
func TestRunMutantIDPrintsDirectiveWarningsOnce(t *testing.T) {
	dir := writeModuleWithFiles(t, map[string]string{
		"add.go":      "package testmod\n\n// gomutants:disable-next-line ARITHMETC reason=\"x\"\nfunc Add(a, b int) int {\n\treturn a + b\n}\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n",
	})
	t.Chdir(dir)

	out, err := captureStderr(t, func() error {
		return runOneMutant(dir, "add.go:Add:ARITHMETIC_BASE#1")
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if n := strings.Count(out, `"ARITHMETC"`); n != 1 {
		t.Errorf("the unknown-mutator warning appeared %d times, want 1; stderr:\n%s", n, out)
	}
}

// TestDiscoveryPkgsScopesToRunMutantID: under --run-mutant-id, discovery
// parses only the files the id could name; otherwise every file.
func TestDiscoveryPkgsScopesToRunMutantID(t *testing.T) {
	pkgs := []discover.Package{{Dir: "/m", ImportPath: "m", GoFiles: []string{"a.go", "b.go"}}}
	mr := &mutationRun{pkgs: pkgs, projectDir: "/m"}
	if got := mr.discoveryPkgs(); !slices.Equal(got[0].GoFiles, []string{"a.go", "b.go"}) {
		t.Errorf("without an id: GoFiles = %v, want both files", got[0].GoFiles)
	}
	mr.cfg.RunMutantID = "b.go:F:ARITHMETIC_BASE#1"
	if got := mr.discoveryPkgs(); !slices.Equal(got[0].GoFiles, []string{"b.go"}) {
		t.Errorf("with an id in b.go: GoFiles = %v, want [b.go]", got[0].GoFiles)
	}
}

// TestChangedLinesAsksGitOnce: the second call returns what the first one
// read, without running git — projectDir here is no repository, so a
// second git call would fail.
func TestChangedLinesAsksGitOnce(t *testing.T) {
	ranges := map[string][]discover.LineRange{"a.go": {{Start: 1, End: 2}}}
	mr := &mutationRun{projectDir: t.TempDir(), diffLoaded: true, diffRoot: "/root", diffRanges: ranges}
	mr.cfg.ChangedSince = "HEAD"
	root, got, err := mr.changedLines(context.Background())
	if err != nil {
		t.Fatalf("changedLines: %v", err)
	}
	if root != "/root" || len(got["a.go"]) != 1 {
		t.Errorf("changedLines = (%q, %v), want the memoized (/root, %v)", root, got, ranges)
	}

	mr.diffLoaded = false
	if _, _, err := mr.changedLines(context.Background()); err == nil {
		t.Fatal("without the memo, changedLines must ask git, which fails outside a repository")
	}
}

func TestRunMutantIDSuppressedIsUsageError(t *testing.T) {
	dir := writeModuleWithFiles(t, map[string]string{
		"add.go": "package testmod\n\nfunc Add(a, b int) int {\n" +
			"\treturn a + b // gomutants:disable ARITHMETIC_BASE reason=\"checked elsewhere\"\n}\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n",
	})
	t.Chdir(dir)
	// The id resolves — the directive filter runs after FilterByStableID —
	// so without the guard this run would test nothing and exit 0. The
	// directive needs only the source, so the early check reports it
	// before coverage or the baseline is paid for.
	stubSlowPhases(t)

	err := runOneMutant(dir, "add.go:Add:ARITHMETIC_BASE#1")
	requireExitCode(t, err, exitCodeUsageError)
	want := `the mutant matching --run-mutant-id "add.go:Add:ARITHMETIC_BASE#1" is suppressed at add.go:4 (checked elsewhere)`
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
}

func TestRunMutantIDWithoutVerdictIsError(t *testing.T) {
	dir := writeModuleWithFiles(t, map[string]string{
		// Sub has no test, so its mutant comes back NOT COVERED: a status
		// that leaves the efficacy denominator empty and would otherwise
		// exit 0 through the skipped gate.
		"add.go": "package testmod\n\nfunc Add(a, b int) int {\n\treturn a + b\n}\n\n" +
			"func Sub(a, b int) int {\n\treturn a - b\n}\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n",
	})
	orig, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(orig)

	err := run(context.Background(), []string{
		"--only", "ARITHMETIC_BASE",
		"--run-mutant-id", "add.go:Sub:ARITHMETIC_BASE#1",
		"--threshold-efficacy", "100",
		"-w", "1", "--cache=off",
		"-o", filepath.Join(dir, "report.json"),
		"testmod",
	})
	// Exit 1, not 2: the invocation was fine, the measurement was not.
	requireExitCode(t, err, exitCodeRuntimeError)
	want := `--run-mutant-id "add.go:Sub:ARITHMETIC_BASE#1" produced no verdict: the mutant is NOT COVERED`
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
}

func TestRunMutantDroppedError(t *testing.T) {
	suppression := func(reason string) []discover.Suppression {
		return []discover.Suppression{{
			Mutant: mutator.Mutant{RelFile: "pkg/a.go", Line: 12},
			Reason: reason,
		}}
	}
	tests := []struct {
		name         string
		changedSince string
		suppressed   []discover.Suppression
		want         string
	}{
		{
			name:       "suppressed with reason",
			suppressed: suppression("commutative"),
			want:       `the mutant matching --run-mutant-id "a#1" is suppressed at pkg/a.go:12 (commutative)`,
		},
		{
			name:       "suppressed without reason",
			suppressed: suppression(""),
			want:       `the mutant matching --run-mutant-id "a#1" is suppressed at pkg/a.go:12 (no reason)`,
		},
		{
			name:         "outside the diff",
			changedSince: "origin/main",
			want:         `the mutant matching --run-mutant-id "a#1" is not on any line changed since "origin/main"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := runMutantDroppedError("a#1", tt.changedSince, tt.suppressed)
			if got.Error() != tt.want {
				t.Errorf("error = %q, want %q", got.Error(), tt.want)
			}
		})
	}
}

// TestEmbedFilesByDir asserts the shape cache.Deps.EmbedFiles expects:
// keyed by package directory, valued by go list's dir-relative paths, and
// with embed-less packages left out entirely.
func TestEmbedFilesByDir(t *testing.T) {
	got := embedFilesByDir([]discover.Package{
		{Dir: "/m/a", ImportPath: "m/a", EmbedFiles: []string{"data/schema.json", "tmpl/x.tmpl"}},
		{Dir: "/m/b", ImportPath: "m/b"},
		{Dir: "/m/c", ImportPath: "m/c", EmbedFiles: []string{}},
	})

	if len(got) != 1 {
		t.Fatalf("embedFilesByDir = %v, want only the embedding package", got)
	}
	if !slices.Equal(got["/m/a"], []string{"data/schema.json", "tmpl/x.tmpl"}) {
		t.Errorf("got[\"/m/a\"] = %v, want both embed inputs", got["/m/a"])
	}
}

// TestWriteReportsRecheckHint: when a mutant lived, the summary is
// followed by the flags that re-check one — except under --run-mutant-id,
// whose command line already is the re-check.
func TestWriteReportsRecheckHint(t *testing.T) {
	for name, tc := range map[string]struct {
		runMutantID string
		want        bool
	}{
		"full run":        {want: true},
		"--run-mutant-id": {runMutantID: "add.go:Add:ARITHMETIC_BASE#1"},
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			mr := &mutationRun{
				cfg: config.Config{Output: filepath.Join(t.TempDir(), "report.json"), RunMutantID: tc.runMutantID},
				mutants: []mutator.Mutant{{
					StableID: "add.go:Add:ARITHMETIC_BASE#1", RelFile: "add.go", Status: mutator.StatusLived,
				}},
				term: report.NewTerminal(&buf, 0, false, true),
			}
			if _, err := mr.writeReports(); err != nil {
				t.Fatal(err)
			}
			got := buf.String()
			if hint := strings.Contains(got, "Re-check a survivor: re-run the same command, adding before the packages\n"); hint != tc.want {
				t.Errorf("hint=%v, want %v; output:\n%s", hint, tc.want, got)
			}
		})
	}
}

// ttyBuffer captures output while reporting itself as a character device,
// so report.NewTerminal draws the live progress bar as it would on a real
// terminal.
type ttyBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *ttyBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *ttyBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (*ttyBuffer) Stat() (os.FileInfo, error) { return charDeviceInfo{}, nil }

type charDeviceInfo struct{}

func (charDeviceInfo) Name() string       { return "tty" }
func (charDeviceInfo) Size() int64        { return 0 }
func (charDeviceInfo) Mode() os.FileMode  { return os.ModeDevice | os.ModeCharDevice }
func (charDeviceInfo) ModTime() time.Time { return time.Time{} }
func (charDeviceInfo) IsDir() bool        { return false }
func (charDeviceInfo) Sys() any           { return nil }

// TestRunTTYProgressBarEndsBeforeEquivalencePhase: on a TTY the progress
// bar is redrawn with a leading \r and no trailing newline, so the line
// must be ended before a post-test phase prints — otherwise the phase text
// is glued onto the bar ("... 100%  1sDetecting equivalent mutants...").
func TestRunTTYProgressBarEndsBeforeEquivalencePhase(t *testing.T) {
	dir := setupTinyProject(t)
	t.Chdir(dir)

	var out ttyBuffer
	origStdout := stdout
	stdout = &out
	defer func() { stdout = origStdout }()

	err := run(context.Background(), []string{
		"--only", "ARITHMETIC_BASE",
		"--detect-equivalent",
		"-w", "1",
		"-o", filepath.Join(dir, "report.json"),
		"testmod",
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "\rTesting mutants [") {
		t.Fatalf("no TTY progress bar drawn; output:\n%q", got)
	}
	const phase = "Detecting equivalent mutants..."
	i := strings.Index(got, phase)
	if i < 0 {
		t.Fatalf("equivalence phase not printed; output:\n%q", got)
	}
	if i == 0 || got[i-1] != '\n' {
		t.Errorf("equivalence phase not on its own line, got %q", got[strings.LastIndex(got[:i], "\r"):i+len(phase)])
	}
	// The phase line ends itself; Summary must not end the bar's line again,
	// which would leave two blank lines before the counts.
	if strings.Contains(got, "equivalent\n\n\n") {
		t.Errorf("doubled blank line before the summary; output:\n%q", got[i:])
	}
}

func TestRun_ResolveDepsErrorDisablesCache(t *testing.T) {
	dir := setupTinyProject(t)
	t.Chdir(dir)

	origRD := resolveDepsFunc
	defer func() { resolveDepsFunc = origRD }()
	resolveDepsFunc = func(context.Context, string, string, []string, string) (*discover.PackageDeps, error) {
		return nil, errors.New("deps boom")
	}

	cachePath := filepath.Join(dir, ".gomutants-cache.json")
	var warnBuf bytes.Buffer
	origStderr := stderr
	stderr = &warnBuf
	defer func() { stderr = origStderr }()

	_, err := captureOutput(t, func() error {
		return run(context.Background(), []string{
			"--only", "ARITHMETIC_BASE",
			"-w", "1",
			"-o", filepath.Join(dir, "r.json"),
			"--cache", cachePath,
			"testmod",
		})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(warnBuf.String(), "deps boom") {
		t.Errorf("stderr = %q, want warning mentioning 'deps boom'", warnBuf.String())
	}
	if _, statErr := os.Stat(cachePath); !os.IsNotExist(statErr) {
		t.Errorf("cache file must not be written when dependency resolution fails: stat=%v", statErr)
	}
}

func TestRun_ResolveDepsIncludesCoverPkg(t *testing.T) {
	dir := setupTinyProject(t)
	t.Chdir(dir)

	var gotPatterns []string
	origRD := resolveDepsFunc
	defer func() { resolveDepsFunc = origRD }()
	resolveDepsFunc = func(ctx context.Context, d, goroot string, patterns []string, tags string) (*discover.PackageDeps, error) {
		gotPatterns = append([]string(nil), patterns...)
		return origRD(ctx, d, goroot, patterns, tags)
	}

	_, err := captureOutput(t, func() error {
		return run(context.Background(), []string{
			"--only", "ARITHMETIC_BASE",
			"--coverpkg", "testmod,./...",
			"-w", "1",
			"-o", filepath.Join(dir, "r.json"),
			"--cache", filepath.Join(dir, ".gomutants-cache.json"),
			"testmod",
		})
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !slices.Contains(gotPatterns, "./...") {
		t.Errorf("resolveDepsFunc patterns = %v, want --coverpkg entries included", gotPatterns)
	}
}

func TestFlagName(t *testing.T) {
	cases := []struct {
		in             string
		wantName       string
		wantTestPrefix bool
		wantOK         bool
	}{
		{"-short", "short", false, true},
		{"--short", "short", false, true},
		{"-count=2", "count", false, true},
		{"--count=2", "count", false, true},
		{"-rapid.checks=20", "rapid.checks", false, true},
		{"-test.run=TestFoo", "run", true, true},
		{"--test.run=TestFoo", "run", true, true},
		{"-test.coverprofile=/tmp/c.out", "coverprofile", true, true},
		{"-testdata=x", "testdata", false, true},
		{"all=-N", "", false, false},
		{"./...", "", false, false},
		{"", "", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			name, hasTest, ok := flagName(tc.in)
			if ok != tc.wantOK || hasTest != tc.wantTestPrefix || name != tc.wantName {
				t.Errorf("flagName(%q) = (%q, %v, %v), want (%q, %v, %v)",
					tc.in, name, hasTest, ok, tc.wantName, tc.wantTestPrefix, tc.wantOK)
			}
		})
	}
}

func TestSplitAndTrim(t *testing.T) {
	tests := []struct {
		input string
		want  []string
	}{
		{"a,b,c", []string{"a", "b", "c"}},
		{" a , b , c ", []string{"a", "b", "c"}},
		{"single", []string{"single"}},
		{"  spaced  ", []string{"spaced"}},
		{"", nil},
		{",,,", nil},
	}
	for _, tc := range tests {
		got := splitAndTrim(tc.input)
		if !slices.Equal(got, tc.want) {
			t.Errorf("splitAndTrim(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}
}

func TestLoadConfigOverlaysCLIOnYAML(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, ".gomutants.yml")
	yamlBody := `workers: 4
test-cpu: 2
timeout-coefficient: 15
timeout-margin: 4.5
timeout-min: 5s
adaptive-timeout: true
detect-equivalent: true
checkpoint-interval: 30s
tags: integration
test-flags: -short
memory-cap: 4GiB
exclude-calls:
  - "fromyaml.*"
exclude-calls-defaults: false
`
	if err := os.WriteFile(cfgPath, []byte(yamlBody), 0o644); err != nil {
		t.Fatal(err)
	}

	// Unpassed CLI flags preserve YAML values.
	opts, err := parseFlags([]string{"--config", cfgPath})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	cfg, _, err := loadConfig(opts)
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Workers != 4 || cfg.TestCPU != 2 || cfg.TimeoutCoefficient != 15 ||
		cfg.TimeoutMargin != 4.5 || cfg.TimeoutMin != 5*time.Second ||
		!cfg.AdaptiveTimeout || !cfg.DetectEquivalent || cfg.CheckpointInterval != 30*time.Second ||
		cfg.Tags != "integration" || cfg.TestFlags != "-short" || cfg.MemoryCap != "4GiB" ||
		!slices.Equal(cfg.ExcludeCalls, []string{"fromyaml.*"}) || cfg.ExcludeCallsDefaults {
		t.Fatalf("unpassed CLI flags clobbered YAML: %+v", cfg)
	}

	// Explicit CLI flags (including =false and =0) override YAML.
	opts2, err := parseFlags([]string{
		"--config", cfgPath,
		"--workers=8",
		"--adaptive-timeout=false",
		"--detect-equivalent=false",
		"--checkpoint-interval=0",
		"--exclude-calls=log.Print*, *.Debug",
		"--exclude-calls-defaults=true",
		"--memory-cap=off",
		"--integration",
	})
	if err != nil {
		t.Fatalf("parseFlags override: %v", err)
	}
	cfg2, _, err := loadConfig(opts2)
	if err != nil {
		t.Fatalf("loadConfig override: %v", err)
	}
	if cfg2.Workers != 8 || cfg2.AdaptiveTimeout || cfg2.DetectEquivalent ||
		cfg2.CheckpointInterval != 0 || !cfg2.ExcludeCallsDefaults ||
		!slices.Equal(cfg2.ExcludeCalls, []string{"log.Print*", "*.Debug"}) ||
		cfg2.MemoryCap != "off" || !cfg2.Integration || cfg2.Tags != "integration" {
		t.Fatalf("CLI override mismatch: %+v", cfg2)
	}
}
