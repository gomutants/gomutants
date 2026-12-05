package discover

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/gomutants/gomutants/internal/mutator"
)

const directivePrefix = "gomutants:"

var directivePrefixBytes = []byte(directivePrefix)

type directiveKind int

const (
	directiveSameLine directiveKind = iota
	directiveNextLine
	directiveFunc
	directiveRegexp
)

var directiveKinds = map[string]directiveKind{
	"disable":           directiveSameLine,
	"disable-next-line": directiveNextLine,
	"disable-func":      directiveFunc,
	"disable-regexp":    directiveRegexp,
}

// defaultRegistry validates directive mutator names against the same
// registered-type set as --only/--disable (independent of user filters so
// typos always surface).
var defaultRegistry = mutator.NewRegistry()

// directive is a parsed `// gomutants:disable*` source annotation.
// Mutators nil means "all mutators". FuncStart/FuncEnd are populated
// only for directiveFunc; Regexp only for directiveRegexp.
type directive struct {
	Kind      directiveKind
	Mutators  map[mutator.MutationType]struct{}
	Reason    string
	FuncStart int
	FuncEnd   int
	Regexp    *regexp.Regexp
}

type Suppression struct {
	Mutant mutator.Mutant
	Reason string
}

func warnf(w io.Writer, relPath string, line int, format string, args ...any) {
	fmt.Fprintf(w, "gomutants: %s:%d: "+format+"\n", append([]any{relPath, line}, args...)...)
}

// FilterByDirectives drops mutants matched by any `// gomutants:disable*`
// directive in their source file, reusing the parse cache from Discover.
// Malformed directives and unknown mutator names are written to warn (or
// os.Stderr when warn is nil) and the offending directive (or name) is
// dropped. A file absent from files is treated as having no directives.
func FilterByDirectives(fset *token.FileSet, mutants []mutator.Mutant, files map[string]*ParsedFile, warn io.Writer) ([]mutator.Mutant, []Suppression) {
	if warn == nil {
		warn = os.Stderr
	}
	indexes := make(map[string]*fileIndex)
	kept := make([]mutator.Mutant, 0, len(mutants))
	var suppressed []Suppression
	for _, m := range mutants {
		idx, seen := indexes[m.File]
		if !seen {
			idx = buildFileIndex(fset, files[m.File], m.RelFile, warn)
			indexes[m.File] = idx
		}
		if d, ok := matchMutant(idx, m); ok {
			suppressed = append(suppressed, Suppression{Mutant: m, Reason: d.Reason})
			continue
		}
		kept = append(kept, m)
	}
	return kept, suppressed
}

// fileIndex organises directives so each mutant lookup is O(1) for
// line-scoped directives (same-line appended before next-line to preserve
// priority) and O(F+R) for func-scope and regexp.
type fileIndex struct {
	byLine  map[int][]directive
	funcs   []directive
	regexps []directive
	lines   []string
}

type pendingNextLine struct {
	d          directive
	sourceLine int
}

func buildFileIndex(fset *token.FileSet, pf *ParsedFile, relPath string, warn io.Writer) *fileIndex {
	if pf == nil {
		return &fileIndex{}
	}
	// gomutants:disable-next-line BRANCH_IF reason="fast-path optimisation; identical observable when removed (the slow path also yields an empty index for files without the prefix)"
	if !bytes.Contains(pf.Src, directivePrefixBytes) {
		return &fileIndex{}
	}

	funcRangeByDocPos := indexFuncDocRanges(fset, pf.File)
	b := fileIndexBuilder{
		idx:     &fileIndex{byLine: make(map[int][]directive)},
		fset:    fset,
		relPath: relPath,
		warn:    warn,
	}

	for _, cg := range pf.File.Comments {
		funcRange, isFuncDoc := funcRangeByDocPos[cg.Pos()]
		for _, c := range cg.List {
			b.addComment(c, funcRange, isFuncDoc)
		}
	}

	// Only materialise the line array if we actually need to scan source
	// text — for files with only same-line and disable-func directives,
	// this skips the allocation entirely.
	// gomutants:disable-next-line CONDITIONALS_BOUNDARY,INTEGER_DECREMENT reason="optimisation gate; widening `> 0` to `>= 0` or `> -1` (always true) just allocates lines unnecessarily, no observable change"
	if len(b.pending) > 0 || len(b.idx.regexps) > 0 {
		b.idx.lines = strings.Split(string(pf.Src), "\n")
	}
	for _, p := range b.pending {
		target := nextNonCommentLine(b.idx.lines, p.sourceLine)
		if target == 0 {
			warnf(warn, relPath, p.sourceLine, "disable-next-line has no following code (skipped)")
			continue
		}
		b.idx.byLine[target] = append(b.idx.byLine[target], p.d)
	}
	return b.idx
}

type fileIndexBuilder struct {
	idx     *fileIndex
	pending []pendingNextLine
	fset    *token.FileSet
	relPath string
	warn    io.Writer
}

func indexFuncDocRanges(fset *token.FileSet, file *ast.File) map[token.Pos][2]int {
	ranges := make(map[token.Pos][2]int)
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Doc == nil || fd.Body == nil {
			continue
		}
		startLine := fset.Position(fd.Body.Lbrace).Line
		endLine := fset.Position(fd.Body.Rbrace).Line
		ranges[fd.Doc.Pos()] = [2]int{startLine, endLine}
	}
	return ranges
}

func (b *fileIndexBuilder) addComment(c *ast.Comment, funcRange [2]int, isFuncDoc bool) {
	// Block comments (`/* ... */`) reach this point with their
	// delimiters intact, so the directive-prefix check below
	// rejects them — no separate `//` guard needed.
	text := strings.TrimSpace(strings.TrimPrefix(c.Text, "//"))
	if !strings.HasPrefix(text, directivePrefix) {
		return
	}
	line := b.fset.Position(c.Pos()).Line
	d, parsedOK := parseDirective(text, line, b.relPath, b.warn)
	if !parsedOK {
		return
	}
	switch d.Kind {
	case directiveSameLine:
		b.idx.byLine[line] = append(b.idx.byLine[line], d)
	case directiveNextLine:
		b.pending = append(b.pending, pendingNextLine{d, line})
	case directiveFunc:
		if !isFuncDoc {
			warnf(b.warn, b.relPath, line, "disable-func not on a function declaration (skipped)")
			return
		}
		d.FuncStart = funcRange[0]
		d.FuncEnd = funcRange[1]
		b.idx.funcs = append(b.idx.funcs, d)
	case directiveRegexp:
		b.idx.regexps = append(b.idx.regexps, d)
	}
}

func matchMutant(idx *fileIndex, m mutator.Mutant) (directive, bool) {
	for _, d := range idx.byLine[m.Line] {
		if directiveMatchesType(d, m.Type) {
			return d, true
		}
	}
	for _, d := range idx.funcs {
		if m.Line >= d.FuncStart && m.Line <= d.FuncEnd && directiveMatchesType(d, m.Type) {
			return d, true
		}
	}
	for _, d := range idx.regexps {
		if d.Regexp.MatchString(idx.lines[m.Line-1]) && directiveMatchesType(d, m.Type) {
			return d, true
		}
	}
	return directive{}, false
}

// directiveMatchesType reports whether a directive's mutator filter
// applies to the given mutator type. Empty/nil Mutators means "all
// mutators" (the result of either omitting the list or supplying "*").
func directiveMatchesType(d directive, t mutator.MutationType) bool {
	if len(d.Mutators) == 0 {
		return true
	}
	_, ok := d.Mutators[t]
	return ok
}

// parseDirective parses a stripped directive body like
// "disable ARITHMETIC_BASE reason=\"foo\"". The leading "gomutants:" has
// already been verified by the caller; this function consumes from the
// kind onward.
func parseDirective(text string, line int, relPath string, warn io.Writer) (directive, bool) {
	rest := strings.TrimPrefix(text, directivePrefix)
	kindStr, rest := splitFirstWord(rest)

	kind, ok := directiveKinds[kindStr]
	if !ok {
		// Unrecognised kind under the gomutants: namespace. Silent so a
		// future kind added in a newer release doesn't break older runs.
		return directive{}, false
	}

	d := directive{Kind: kind}

	if kind == directiveRegexp {
		patStr, after := splitFirstWord(rest)
		if patStr == "" {
			warnf(warn, relPath, line, "disable-regexp missing pattern (skipped)")
			return directive{}, false
		}
		re, err := regexp.Compile(patStr)
		if err != nil {
			warnf(warn, relPath, line, "disable-regexp invalid pattern %q: %v (skipped)", patStr, err)
			return directive{}, false
		}
		d.Regexp = re
		rest = after
	}

	mutatorsStr, reasonStr, ok := splitMutatorsAndReason(rest)
	if !ok {
		warnf(warn, relPath, line, "malformed reason= (skipped)")
		return directive{}, false
	}
	d.Reason = reasonStr

	if mutatorsStr != "*" {
		d.Mutators = make(map[mutator.MutationType]struct{})
		named := 0
		for name := range strings.SplitSeq(mutatorsStr, ",") {
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			named++
			if !defaultRegistry.IsKnown(name) {
				if d.Kind == directiveRegexp {
					warnf(warn, relPath, line, "unknown mutator %q in disable-regexp directive (note: patterns cannot contain whitespace; use \\s) (skipped)", name)
				} else {
					warnf(warn, relPath, line, "unknown mutator %q in directive (skipped)", name)
				}
				continue
			}
			d.Mutators[mutator.MutationType(name)] = struct{}{}
		}
		// If the user named at least one mutator and every name was unknown,
		// drop the directive — falling back to "all" would let a typo like
		// `TYPP_O` silently disable every mutator on the line, masking the
		// exact failure mode mutation testing is meant to surface.
		if named > 0 && len(d.Mutators) == 0 {
			warnf(warn, relPath, line, "all named mutators unknown (skipped)")
			return directive{}, false
		}
	}

	return d, true
}

func splitFirstWord(s string) (first, rest string) {
	s = strings.TrimLeft(s, " \t")
	i := strings.IndexAny(s, " \t")
	if i == -1 {
		return s, ""
	}
	return s[:i], strings.TrimLeft(s[i:], " \t")
}

// splitMutatorsAndReason parses an optional mutator list followed by an
// optional `reason="..."`. Returns ok=false if `reason=` is present but
// malformed (e.g., unbalanced quotes, trailing junk).
func splitMutatorsAndReason(s string) (mutators, reason string, ok bool) {
	before, tail, found := strings.Cut(strings.TrimSpace(s), "reason=")
	mutators = strings.TrimSpace(before)
	if !found {
		return mutators, "", true
	}
	quoted, err := strconv.QuotedPrefix(tail)
	if err != nil || strings.TrimSpace(tail[len(quoted):]) != "" {
		return "", "", false
	}
	val, _ := strconv.Unquote(quoted)
	return mutators, val, true
}

// nextNonCommentLine returns the smallest line number > directiveLine
// whose source is neither blank nor a `//` comment, or 0 if none.
func nextNonCommentLine(lines []string, directiveLine int) int {
	for l := directiveLine + 1; l <= len(lines); l++ {
		trimmed := strings.TrimSpace(lines[l-1])
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			continue
		}
		return l
	}
	return 0
}
