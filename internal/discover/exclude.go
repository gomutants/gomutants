package discover

import (
	"fmt"
	"go/ast"
	"go/token"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/gomutants/gomutants/internal/mutator"
)

type regexpSet []*regexp.Regexp

func (s regexpSet) match(str string) bool {
	for _, re := range s {
		if re.MatchString(str) {
			return true
		}
	}
	return false
}

// relSlashPath returns absPath relative to root with forward slashes,
// falling back to the slash-form absPath when filepath.Rel fails (e.g.
// empty or relative root against an absolute path).
func relSlashPath(root, absPath string) string {
	rel, err := filepath.Rel(root, absPath)
	if err != nil {
		return filepath.ToSlash(absPath)
	}
	return filepath.ToSlash(rel)
}

// Excluder matches module-relative file paths against a set of compiled
// regexps. A nil *Excluder matches nothing, so callers can treat "no
// patterns configured" and "all patterns missed" the same way without a
// nil check at every call site.
type Excluder struct {
	regexpSet
}

// NewExcluder compiles each non-empty spec into a regexp. Whitespace-only
// specs are skipped (CLI parsing already drops them, but YAML lists can
// carry blanks). When no usable patterns remain it returns (nil, nil) so
// the caller gets a no-op Excluder rather than an empty one.
func NewExcluder(specs []string) (*Excluder, error) {
	patterns := make(regexpSet, 0, len(specs))
	for _, s := range specs {
		// Skip blank entries (empty or whitespace-only) without trimming the
		// pattern itself, so a deliberate space inside a regexp survives.
		if strings.TrimSpace(s) == "" {
			continue
		}
		re, err := regexp.Compile(s)
		if err != nil {
			return nil, fmt.Errorf("invalid pattern %q: %w", s, err)
		}
		patterns = append(patterns, re)
	}
	if len(patterns) == 0 {
		return nil, nil
	}
	return &Excluder{regexpSet: patterns}, nil
}

// Match reports whether relPath matches any configured pattern. The match
// is unanchored: a pattern like `vendor/` hits anywhere in the path. A nil
// receiver never matches.
func (e *Excluder) Match(relPath string) bool {
	return e != nil && e.match(relPath)
}

// ApplyExcludes returns pkgs with every production file whose module-relative
// path (slash-separated, relative to moduleRoot) matches the Excluder
// dropped, along with the count of files removed. Test files are left
// untouched — they are never mutated. A nil Excluder matches nothing, so
// every file is kept and the count is 0.
//
// Excluded files are removed before discovery so they are never parsed,
// mutated, or pre-read. A package that exclusion empties of all its
// production files is dropped from the result; packages that were already
// production-empty (test-only, asm-only) are preserved unchanged.
func ApplyExcludes(pkgs []Package, e *Excluder, moduleRoot string) ([]Package, int) {
	kept, excluded := ApplyExcludesDetailed(pkgs, e, moduleRoot)
	return kept, len(excluded)
}

// ApplyExcludesDetailed behaves like ApplyExcludes and returns the sorted
// module-relative slash paths of every excluded production file.
func ApplyExcludesDetailed(pkgs []Package, e *Excluder, moduleRoot string) ([]Package, []string) {
	var excluded []string
	out := make([]Package, 0, len(pkgs))
	for _, p := range pkgs {
		kept := make([]string, 0, len(p.GoFiles))
		for _, f := range p.GoFiles {
			rel := relSlashPath(moduleRoot, filepath.Join(p.Dir, f))
			if e.Match(rel) {
				excluded = append(excluded, rel)
				continue
			}
			kept = append(kept, f)
		}
		// Drop only packages that exclusion emptied: they had production
		// files and have none left, so they contribute no mutants. Leave
		// already-empty packages as-is to preserve pre-exclude behavior.
		if len(p.GoFiles) > 0 && len(kept) == 0 {
			continue
		}
		p.GoFiles = kept
		out = append(out, p)
	}
	return out, excluded
}

// unknownReceiver stands in for a call receiver that isn't a plain
// identifier chain — `getLogger().Info(...)` renders as `_.Info`. It is
// deliberately dot-free so a receiver glob (`*.Info`) still matches while
// a package glob (`log.*`) does not.
const unknownReceiver = "_"

// CallExcluder matches rendered call selectors (`log.Printf`,
// `logger.Debug`, `s.log.Errorf`) against glob patterns, where `*` stands
// for any run of characters. A nil *CallExcluder matches nothing.
type CallExcluder struct {
	regexpSet
}

// NewCallExcluder compiles each non-blank spec into an anchored regexp.
// Blank specs are skipped; when none remain it returns (nil, nil).
// All-asterisk specs (which would match every call) and invalid UTF-8
// specs are rejected.
func NewCallExcluder(specs []string) (*CallExcluder, error) {
	patterns := make(regexpSet, 0, len(specs))
	for _, s := range specs {
		spec := strings.TrimSpace(s)
		if spec == "" {
			continue
		}
		if strings.Trim(spec, "*") == "" {
			return nil, fmt.Errorf("pattern %q matches every call; list the calls to exclude instead", s)
		}
		if !utf8.ValidString(spec) {
			return nil, fmt.Errorf("pattern %q is not valid UTF-8", s)
		}
		patterns = append(patterns, regexp.MustCompile(globToRegexp(spec)))
	}
	if len(patterns) == 0 {
		return nil, nil
	}
	return &CallExcluder{regexpSet: patterns}, nil
}

// Match reports whether selector matches any configured pattern. Patterns
// are anchored: `log.Print` matches only `log.Print`, not `log.Println`
// — use `log.Print*` for that. A nil receiver never matches.
func (c *CallExcluder) Match(selector string) bool {
	return c != nil && c.match(selector)
}

// globToRegexp translates a selector glob into an anchored regexp source.
// Every character except `*` is literal — dots especially.
func globToRegexp(glob string) string {
	parts := strings.Split(glob, "*")
	for i, part := range parts {
		parts[i] = regexp.QuoteMeta(part)
	}
	return "^" + strings.Join(parts, ".*") + "$"
}

// FilterByCalls drops mutants that fall inside a call whose selector
// matches the excluder — the Go analogue of PITest's avoidCallsTo, aimed
// at operators inside logging and telemetry arguments that no test can
// reasonably assert on. Returns the surviving mutants and the
// suppressions for reporting.
//
// files is the parse cache from Discover; a missing entry is treated as
// having no excluded calls rather than re-read from disk.
func FilterByCalls(fset *token.FileSet, mutants []mutator.Mutant, files map[string]*ParsedFile, ce *CallExcluder) ([]mutator.Mutant, []Suppression) {
	if ce == nil {
		return mutants, nil
	}

	spansByFile := make(map[string][]callSpan)
	kept := make([]mutator.Mutant, 0, len(mutants))
	var suppressed []Suppression
	for _, m := range mutants {
		if _, seen := spansByFile[m.File]; !seen {
			spansByFile[m.File] = buildCallSpans(fset, files[m.File], ce)
		}
		if selector, hit := matchCallSpan(spansByFile[m.File], m); hit {
			suppressed = append(suppressed, Suppression{Mutant: m, Reason: "exclude-calls: " + selector})
			continue
		}
		kept = append(kept, m)
	}
	return kept, suppressed
}

// callSpan is the half-open byte range [start, end) of one matched call,
// tagged with the selector that matched so the suppression can name it.
type callSpan struct {
	start    int
	end      int
	selector string
}

// matchCallSpan reports whether the mutant's byte range sits entirely inside
// a matched call, returning the selector that matched.
func matchCallSpan(spans []callSpan, m mutator.Mutant) (string, bool) {
	for _, s := range spans {
		// Both bounds are inclusive of the call's own extent, which is what
		// makes STATEMENT_REMOVE of a bare `log.Printf(...)` statement —
		// whose span is exactly the call — match.
		if m.StartOffset >= s.start && m.EndOffset <= s.end {
			return s.selector, true
		}
	}
	return "", false
}

// buildCallSpans collects the disjoint spans of every matching call in one
// file, extending to the enclosing `defer` or `go` statement when the deferred
// or spawned call itself matches. A matched subtree is not descended into so
// nested calls stay covered by the outermost matching call.
func buildCallSpans(fset *token.FileSet, pf *ParsedFile, ce *CallExcluder) []callSpan {
	if pf == nil {
		return nil
	}
	var spans []callSpan
	ast.Inspect(pf.File, func(n ast.Node) bool {
		call := callExprOf(n)
		if call == nil {
			return true
		}
		selector := renderCallSelector(call.Fun)
		if selector == "" || !ce.Match(selector) {
			return true
		}
		spans = append(spans, callSpan{
			start:    fset.Position(n.Pos()).Offset,
			end:      fset.Position(n.End()).Offset,
			selector: selector,
		})
		return false
	})
	return spans
}

func callExprOf(n ast.Node) *ast.CallExpr {
	switch stmt := n.(type) {
	case *ast.CallExpr:
		return stmt
	case *ast.DeferStmt:
		return stmt.Call
	case *ast.GoStmt:
		return stmt.Call
	}
	return nil
}

// renderCallSelector renders a call's function expression as a dotted
// selector: `printf`, `log.Printf`, `s.log.Errorf`, `_.Info`. Returns ""
// for calls with no nameable selector (e.g. immediately-invoked func
// literals), which never match.
func renderCallSelector(fun ast.Expr) string {
	switch e := ast.Unparen(fun).(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return renderReceiver(e.X) + "." + e.Sel.Name
	case *ast.IndexExpr:
		return renderCallSelector(e.X)
	case *ast.IndexListExpr:
		return renderCallSelector(e.X)
	}
	return ""
}

// renderReceiver renders the expression a method is called on. Identifier
// chains render in full (`s.log`); anything else collapses to unknownReceiver.
func renderReceiver(x ast.Expr) string {
	switch e := ast.Unparen(x).(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return renderReceiver(e.X) + "." + e.Sel.Name
	}
	return unknownReceiver
}
