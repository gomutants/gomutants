package runner

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"syscall"

	"github.com/gomutants/gomutants/internal/mutator"
)

var compileErrorRe = regexp.MustCompile(`\.go:\d+:\d+:`)

// testPhaseInfraSignatures are host resource failures recognizable in output
// that may have been produced while the test binary was running. Generic
// wordings are qualified with runtime/OS prefixes so tested code printing
// ordinary error messages cannot launder a genuine kill into INFRA ERROR.
var testPhaseInfraSignatures = []string{
	"no space left on device",
	"disk quota exceeded",
	"cannot allocate memory",
	"fatal error: out of memory",
	"runtime: out of memory",
	"runtime: failed to create new os thread",
	"too many open files",
	"read-only file system",
	"input/output error",
	"text file busy",
}

// buildPhaseInfraSignatures are wordings too generic to trust from a running
// test, but unambiguous when produced solely by the Go toolchain during build
// or by gomutants' own syscalls.
var buildPhaseInfraSignatures = []string{
	"out of memory",
	"resource temporarily unavailable",
}

// infrastructureErrnos are typed syscall errors recognized in gomutants' own
// setup steps (staging files, starting subprocesses).
var infrastructureErrnos = []error{
	syscall.ENOSPC,
	syscall.EDQUOT,
	syscall.ENOMEM,
	syscall.EMFILE,
	syscall.ENFILE,
	syscall.EROFS,
	syscall.EIO,
	syscall.EAGAIN,
	syscall.ETXTBSY,
}

const (
	testFailureMarker = "--- FAIL: "
	panicMarker       = "panic: "
	sigkillMessage    = "signal: killed"
)

// detected reports whether a test binary's output shows the mutation was
// detected via a per-test failure line or an uncaught panic.
func detected(output string) bool {
	return strings.Contains(output, testFailureMarker) ||
		hasLineWithPrefix(output, panicMarker)
}

// hasLineWithPrefix reports whether any line of s starts with prefix.
func hasLineWithPrefix(s, prefix string) bool {
	return strings.HasPrefix(s, prefix) || strings.Contains(s, "\n"+prefix)
}

// unexplainedKill reports whether the process died on an external SIGKILL
// (neither the RSS monitor nor the per-mutant deadline).
func unexplainedKill(runErr error, stdout string) bool {
	return strings.Contains(runErr.Error(), sigkillMessage) ||
		hasLineWithPrefix(stdout, sigkillMessage)
}

func matchesAnySignature(lower string, signatures []string) bool {
	for _, signature := range signatures {
		if strings.Contains(lower, signature) {
			return true
		}
	}
	return false
}

// isInfrastructureErr reports whether err is, or wraps, a host resource failure.
func isInfrastructureErr(err error) bool {
	for _, errno := range infrastructureErrnos {
		if errors.Is(err, errno) {
			return true
		}
	}
	lower := strings.ToLower(err.Error())
	return matchesAnySignature(lower, buildPhaseInfraSignatures) ||
		matchesAnySignature(lower, testPhaseInfraSignatures)
}

// setupErrorStatus classifies a failure in per-mutant staging or process start.
func setupErrorStatus(err error) mutator.MutantStatus {
	if isInfrastructureErr(err) {
		return mutator.StatusInfraError
	}
	return mutator.StatusNotViable
}

// classifyTestOutcome decides a mutant's terminal status from a test-binary run.
//
// Priority order:
//  1. memKilled → Killed if binary failed after reporting detection, else TimedOut.
//  2. runErr == nil → Lived.
//  3. testCtxErr == DeadlineExceeded → TimedOut.
//  4. truncated || detected(output) → Killed (output settles the kill, or truncation
//     makes absence of failure markers unsound).
//  5. test-phase infra signature or unexplained SIGKILL → InfraError.
//  6. Otherwise → Killed.
func classifyTestOutcome(runErr error, memKilled bool, testCtxErr error, output string, truncated bool) mutator.MutantStatus {
	if memKilled {
		if runErr != nil && detected(output) {
			return mutator.StatusKilled
		}
		return mutator.StatusTimedOut
	}
	if runErr == nil {
		return mutator.StatusLived
	}
	if testCtxErr == context.DeadlineExceeded {
		return mutator.StatusTimedOut
	}
	if truncated || detected(output) {
		return mutator.StatusKilled
	}
	if matchesAnySignature(strings.ToLower(output), testPhaseInfraSignatures) ||
		unexplainedKill(runErr, output) {
		return mutator.StatusInfraError
	}
	return mutator.StatusKilled
}

// classifyBuildFailure decides the status of a mutant whose `go test -c` build
// failed (excluding build-phase RSS cap kills, handled directly as InfraError).
//
// Priority order:
//  1. stderr carries a `file.go:N:N:` compile diagnostic → NotViable.
//  2. build- or test-phase infra signature, or external SIGKILL → InfraError.
//  3. Otherwise → Killed.
func classifyBuildFailure(runErr error, stdout, stderr string) mutator.MutantStatus {
	if compileErrorRe.MatchString(stderr) {
		return mutator.StatusNotViable
	}
	lower := strings.ToLower(stdout + "\n" + stderr)
	if matchesAnySignature(lower, buildPhaseInfraSignatures) ||
		matchesAnySignature(lower, testPhaseInfraSignatures) ||
		unexplainedKill(runErr, stdout) ||
		strings.Contains(stderr, sigkillMessage) {
		return mutator.StatusInfraError
	}
	return mutator.StatusKilled
}
