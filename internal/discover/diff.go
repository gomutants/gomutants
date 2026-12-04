package discover

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gomutants/gomutants/internal/mutator"
)

// diffMaxBufSize is both the initial allocation and the maximum line size
// for the unified-diff scanner. Keeping init == max means the scanner
// never grows, which removes the equivalent mutant produced when the
// initial size and the max are independently mutable.
const diffMaxBufSize = 16 * 1024 * 1024

// LineRange is a closed interval [Start, End] of 1-indexed line numbers.
type LineRange struct {
	Start int
	End   int
}

// Contains reports whether line is in [Start, End] inclusive.
func (r LineRange) Contains(line int) bool {
	return line >= r.Start && line <= r.End
}

// GitRoot returns the absolute path to the git working-tree root for dir.
func GitRoot(ctx context.Context, dir string) (string, error) {
	stdout, stderr, err := execCmd(ctx, dir, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("git rev-parse --show-toplevel: %w\n%s", err, stderr)
	}
	return strings.TrimRight(string(stdout), "\n"), nil
}

// looksLikeBadRevision reports whether stderr from `git diff` indicates
// the caller passed a ref that git couldn't resolve. Split out so each
// branch of the OR is independently testable without relying on git's
// exact wording for a given ref-state.
func looksLikeBadRevision(stderr string) bool {
	return strings.Contains(stderr, "unknown revision") ||
		strings.Contains(stderr, "bad revision")
}

// RunGitDiff executes `git diff --unified=0 --merge-base <ref>` in dir and
// returns the changed line ranges per file (paths relative to the git root).
// Lines only deleted at a position (count=0) produce no range — there is
// nothing to mutate. Renames use the new (b/) path.
func RunGitDiff(ctx context.Context, dir, ref string) (map[string][]LineRange, error) {
	stdout, stderr, err := execCmd(ctx, dir, "git", "diff", "--unified=0", "--no-color", "--no-ext-diff", "--merge-base", ref)
	if err != nil {
		if looksLikeBadRevision(stderr) {
			return nil, fmt.Errorf("git diff %s: %w\n%s\nhint: %q is not a valid revision in this repo — if it's a remote branch, try `git fetch`", ref, err, stderr, ref)
		}
		if strings.Contains(stderr, "no merge base") {
			return nil, fmt.Errorf("git diff %s: %w\n%s\nhint: no common ancestor of %q and HEAD is present — if this is a shallow clone, deepen it (`fetch-depth: 0` on actions/checkout)", ref, err, stderr, ref)
		}
		return nil, fmt.Errorf("git diff %s: %w\n%s", ref, err, stderr)
	}
	return ParseUnifiedDiff(bytes.NewReader(stdout))
}

// ParseUnifiedDiff reads a unified diff (as produced by `git diff
// --unified=0`) and returns the changed line ranges per file. Paths are
// taken from the `+++ b/<path>` line; deleted files (`+++ /dev/null`)
// contribute no ranges. Hunk headers carry `+newstart[,newcount]`; we emit
// [newstart, newstart+newcount-1] for each newcount > 0.
func ParseUnifiedDiff(r io.Reader) (map[string][]LineRange, error) {
	ranges := make(map[string][]LineRange)
	var current string

	sc := bufio.NewScanner(r)
	// One fixed-size buffer: large enough for vendored/generated diff
	// lines (>1MB happens), small enough to bound pathological input.
	sc.Buffer(make([]byte, diffMaxBufSize), diffMaxBufSize)
	for sc.Scan() {
		line := sc.Text()
		// if/else (not switch): inside a switch case, `break` exits only
		// the switch — making `continue → break` mutations equivalent
		// here. Using if/else binds break to the surrounding for loop,
		// so mutations on the loop-control statements are detectable.
		if path, ok := strings.CutPrefix(line, "+++ "); ok {
			// Strip trailing tab-prefixed metadata (timestamps).
			path, _, _ = strings.Cut(path, "\t")
			if path == "/dev/null" {
				current = ""
				continue
			}
			current = stripDiffPrefix(path)
		} else if strings.HasPrefix(line, "@@") {
			if current == "" {
				continue
			}
			rng, ok := parseHunkHeader(line)
			if !ok {
				continue
			}
			ranges[current] = append(ranges[current], rng)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("reading diff: %w", err)
	}
	return ranges, nil
}

// stripDiffPrefix removes the standard "a/" or "b/" prefix that git adds
// to diff paths.
func stripDiffPrefix(p string) string {
	if strings.HasPrefix(p, "a/") || strings.HasPrefix(p, "b/") {
		return p[2:]
	}
	return p
}

// parseHunkHeader extracts the +start[,count] range from a unified-diff
// hunk header like "@@ -1,2 +3,4 @@ ctx". Returns ok=false if the header
// is malformed or the new-side count is zero (deletion-only hunk).
func parseHunkHeader(line string) (LineRange, bool) {
	_, after, _ := strings.Cut(line, "+")
	tok, _, found := strings.Cut(after, " ")
	if !found {
		return LineRange{}, false
	}
	startStr, countStr, hasCount := strings.Cut(tok, ",")
	start, _ := strconv.Atoi(startStr)
	if start <= 0 {
		return LineRange{}, false
	}
	count := 1
	if hasCount {
		count, _ = strconv.Atoi(countStr)
	}
	if count <= 0 {
		return LineRange{}, false
	}
	// With count > 0, end < start only where start+count overflowed.
	end := start + count - 1
	if end < start {
		return LineRange{}, false
	}
	return LineRange{Start: start, End: end}, true
}

// FilterByDiff returns the subset of mutants whose (file, line) falls
// inside one of the changed ranges. Paths in ranges are relative to
// gitRoot; mutant File paths are absolute. The input slice is not
// modified; the returned slice is a fresh allocation.
func FilterByDiff(mutants []mutator.Mutant, ranges map[string][]LineRange, gitRoot string) []mutator.Mutant {
	out := make([]mutator.Mutant, 0, len(mutants))
	for _, m := range mutants {
		// filepath.Rel returns ("", err) on every error path, so the
		// rel == "" check below catches both genuine errors and the
		// (impossible-in-practice) empty-target case.
		r, _ := filepath.Rel(gitRoot, m.File)
		// filepath.Rel uses backslashes on Windows; git always uses forward slashes.
		rel := filepath.ToSlash(r)
		if rel == "" {
			continue
		}
		for _, h := range ranges[rel] {
			if h.Contains(m.Line) {
				out = append(out, m)
				break
			}
		}
	}
	return out
}
