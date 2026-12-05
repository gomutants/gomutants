// Package gotest provides shared Go toolchain and test-binary execution
// helpers used by coverage mapping and the mutation runner.
package gotest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// goBuildFlags are the `go build` flags that shape a test binary, each mapped
// to whether it takes a separate value argument. Flags that only change go's
// own output (-n, -x, -v, -work, -json), must come first (-C), or are set by
// gomutants itself (coverage, -o) are omitted.
var goBuildFlags = map[string]bool{
	"a": false, "asan": false, "buildvcs": false, "linkshared": false,
	"modcacherw": false, "msan": false, "race": false, "trimpath": false,
	"asmflags": true, "buildmode": true, "compiler": true, "gccgoflags": true,
	"gcflags": true, "installsuffix": true, "ldflags": true, "mod": true,
	"modfile": true, "p": true, "pgo": true, "pkgdir": true, "tags": true,
	"toolexec": true,
}

// GOROOT returns the GOROOT of the toolchain `go` builds dir's tests with.
// Asking from dir ensures a go.mod toolchain directive or GOTOOLCHAIN switch
// resolves to the active toolchain.
func GOROOT(ctx context.Context, dir string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", "env", "GOROOT") // NOSONAR: locating GOROOT intentionally resolves the active go binary from PATH
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go env GOROOT: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// BuildFlags returns the build flags among userFlags, read as `go test` reads
// them: up to -args, --args, or `--`, keeping a separate value argument paired
// with its flag. `go test -c` rejects unknown test-binary flags (e.g.,
// -rapid.checks=100), which reach the binary via BinaryArgs instead.
func BuildFlags(userFlags []string) []string {
	var out []string
	for i := 0; i < len(userFlags); i++ {
		f := userFlags[i]
		if f == "-args" || f == "--args" || f == "--" {
			break
		}
		if !strings.HasPrefix(f, "-") {
			continue
		}
		name, _, inline := strings.Cut(strings.TrimPrefix(f[1:], "-"), "=")
		takesValue, ok := goBuildFlags[name]
		if !ok {
			continue
		}
		out = append(out, f)
		if takesValue && !inline && i+1 < len(userFlags) {
			i++
			out = append(out, userFlags[i])
		}
	}
	return out
}

// BinaryArgs returns the arguments `go test` passes a compiled test binary for
// flags. It reads them from `go test -n` using the toolchain at goroot (or
// GOROOT(ctx, dir) when goroot is empty), which prints the binary's command
// line without building or running anything, splitting build flags, rewritten
// `-test.*` flags, and `-args` identically to `go test`.
func BinaryArgs(ctx context.Context, dir, goroot, pkg, tags string, flags []string) ([]string, error) {
	if goroot == "" {
		var err error
		goroot, err = GOROOT(ctx, dir)
		if err != nil {
			return nil, err
		}
	}
	args := []string{"test", "-n"}
	if tags != "" {
		args = append(args, "-tags="+tags)
	}
	args = append(append(args, pkg), flags...)
	cmd := exec.CommandContext(ctx, filepath.Join(goroot, "bin", "go"), args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("go test -n %s: %w\n%s", pkg, err, out)
	}
	return parseTestBinaryArgs(string(out))
}

// goTestOwnArg reports whether a test-binary argument belongs to `go test`'s
// own harness (timeout, $WORK paths, test2json) rather than user flags.
func goTestOwnArg(arg string) bool {
	return strings.HasPrefix(arg, "-test.timeout=") ||
		strings.Contains(arg, "$WORK") ||
		arg == "-test.v=test2json"
}

// parseTestBinaryArgs extracts the test binary's argument list from `go test -n`
// output, stripping harness-only arguments named by goTestOwnArg.
func parseTestBinaryArgs(out string) ([]string, error) {
	for line := range strings.Lines(out) {
		var event struct{ Output string }
		if json.Unmarshal([]byte(line), &event) == nil {
			line = event.Output
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || !strings.HasPrefix(fields[0], "$WORK") ||
			!strings.HasSuffix(strings.TrimSuffix(fields[0], ".exe"), ".test") {
			continue
		}
		return slices.DeleteFunc(fields, goTestOwnArg), nil
	}
	return nil, errors.New("go test -n printed no test binary command")
}

// BinaryEnv returns the environment `go test` gives a test binary run from dir:
// the current process environment with goroot/bin prepended to PATH (so tests
// that invoke `go` get the toolchain that built them) and PWD set to dir.
func BinaryEnv(dir, goroot string) []string {
	env := os.Environ()
	if goroot != "" {
		p := filepath.Join(goroot, "bin")
		if old := os.Getenv("PATH"); old != "" {
			p += string(os.PathListSeparator) + old
		}
		env = append(env, "PATH="+p)
	}
	return append(env, "PWD="+dir)
}

// RunPattern returns a -run regex matching exactly the given test names.
func RunPattern(tests []string) string {
	if len(tests) == 0 {
		return ""
	}
	escaped := make([]string, len(tests))
	for i, t := range tests {
		escaped[i] = regexp.QuoteMeta(t)
	}
	return "^(" + strings.Join(escaped, "|") + ")$"
}
