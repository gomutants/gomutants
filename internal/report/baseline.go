package report

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/gomutants/gomutants/internal/mutator"
)

// BaselineSchemaVersion is the on-disk schema version for committed baseline
// files. Bump only on incompatible layout changes so teams never suffer
// unexpected invalidation across routine gomutants upgrades.
const BaselineSchemaVersion = 1

// Baseline is a committed snapshot of known surviving mutants used by
// `--baseline` / `--baseline-update` ratchet mode. It intentionally omits
// line numbers, timestamps, and tool versions so routine edits and upgrades
// produce minimal git diffs.
type Baseline struct {
	SchemaVersion int             `json:"schema_version"`
	GoModule      string          `json:"go_module"`
	Entries       []BaselineEntry `json:"entries"`
}

// BaselineEntry records one known surviving mutant by its function-anchored
// StableID along with its original and replacement tokens for conservative
// ID-churn fallback matching and readable diffs.
type BaselineEntry struct {
	ID          string `json:"id"`
	Original    string `json:"original,omitempty"`
	Replacement string `json:"replacement,omitempty"`
}

// BaselineChurnMatch records a conservative fallback match where an orphaned
// baseline entry was paired with a surviving mutant whose StableID changed
// due to a documented ID-churn event (ordinal shift within the same function,
// repeated declaration shift, or function rename).
type BaselineChurnMatch struct {
	OldID  string `json:"old_id"`
	NewID  string `json:"new_id"`
	Reason string `json:"reason"`
}

// AutoRefresh reports whether this churn pairing is safe for --baseline-update
// to refresh without --baseline-force. Same-declaration shifts
// ("ordinal-shift", "repeated-decl-shift") are auto-refreshable;
// "function-renamed" requires --baseline-force because deleting a function and
// adding an unrelated untested one is indistinguishable from a rename.
func (m BaselineChurnMatch) AutoRefresh() bool {
	return m.Reason != "function-renamed"
}

// BaselineReport summarizes baseline comparison results inside the JSON report.
// ChurnMatched (and ChurnMatches) is a subset of New, not Matched or an
// additional bucket: suspected ID-churn pairings still count as New in check
// mode so delete+add regressions never silently pass CI.
type BaselineReport struct {
	Path         string               `json:"path"`
	Total        int                  `json:"total"`
	Matched      int                  `json:"matched"`
	New          int                  `json:"new"`
	Resolved     int                  `json:"resolved"`
	ChurnMatched int                  `json:"churn_matched,omitempty"`
	ChurnMatches []BaselineChurnMatch `json:"churn_matches,omitempty"`
}

// BaselineOptions configures how CompareBaseline interprets run scope.
type BaselineOptions struct {
	Path string
	// InScopeFiles holds the module-relative slash paths of production files
	// resolved in this run. Baseline entries outside this set are either
	// Preserved (if the file still exists) or Resolved (if deleted on disk).
	InScopeFiles map[string]bool
	// EnabledTypes, when non-nil, restricts scope to the listed MutationType
	// names (e.g. when --only or --disable narrows the mutator set). Unmatched
	// baseline entries whose type is outside EnabledTypes are Preserved rather
	// than Resolved so narrowed mutator runs never wipe unrelated entries.
	EnabledTypes map[string]bool
	// SuppressedIDs holds the StableIDs of mutants dropped by source
	// directives (//gomutants:disable*) or --exclude-calls. Including them
	// keeps suppressed baseline entries out of Phase-2 ID-churn fallback so
	// unrelated new survivors cannot hijack them.
	SuppressedIDs []string
	// PartialScope is true when the run only tested a subset of lines or
	// mutants within in-scope files (e.g. --changed-since or --run-mutant-id).
	// Under PartialScope, untouched baseline entries are never marked Resolved
	// and Phase-2 ID-churn fallback is disabled so unmatched survivors fail
	// safely as new.
	PartialScope bool
	// FileExists reports whether a module-relative slash path still exists on
	// disk. Used when !PartialScope to prune entries for deleted files outside
	// InScopeFiles. When nil, out-of-scope entries are always Preserved.
	FileExists func(relSlashPath string) bool
}

// BaselineDiff is the structured outcome of comparing a run's mutants against
// a loaded Baseline.
type BaselineDiff struct {
	Path         string
	Total        int
	Matched      []mutator.Mutant
	New          []mutator.Mutant
	Resolved     []BaselineEntry
	Preserved    []BaselineEntry
	ChurnMatches []BaselineChurnMatch
	MatchedIDs   map[string]bool
}

// ToReport converts diff into the JSON-serializable BaselineReport summary.
func (d *BaselineDiff) ToReport() *BaselineReport {
	if d == nil {
		return nil
	}
	return &BaselineReport{
		Path:         d.Path,
		Total:        d.Total,
		Matched:      len(d.Matched),
		New:          len(d.New),
		Resolved:     len(d.Resolved),
		ChurnMatched: len(d.ChurnMatches),
		ChurnMatches: slices.Clone(d.ChurnMatches),
	}
}

// UnmatchedNewCount returns the number of New survivors that are not paired
// with any suspected ID-churn match in ChurnMatches.
func (d *BaselineDiff) UnmatchedNewCount() int {
	return d.countNewOutside(false)
}

// BlockingNewCount returns the number of New survivors that --baseline-update
// refuses to accept without --baseline-force (genuinely unmatched survivors
// plus non-auto-refreshable churn pairings such as function-renamed).
func (d *BaselineDiff) BlockingNewCount() int {
	return d.countNewOutside(true)
}

func (d *BaselineDiff) countNewOutside(autoRefreshOnly bool) int {
	if d == nil {
		return 0
	}
	excluded := churnNewIDSet(d.ChurnMatches, autoRefreshOnly)
	n := 0
	for _, m := range d.New {
		if !excluded[m.StableID] {
			n++
		}
	}
	return n
}

func churnNewIDSet(matches []BaselineChurnMatch, autoRefreshOnly bool) map[string]bool {
	set := make(map[string]bool, len(matches))
	for _, cm := range matches {
		if autoRefreshOnly && !cm.AutoRefresh() {
			continue
		}
		set[cm.NewID] = true
	}
	return set
}

// parsedStableID is the decomposed form of "<file>:<anchor>:<TYPE>#<ordinal>".
type parsedStableID struct {
	file       string
	anchor     string
	baseAnchor string
	typ        string
	ordinal    int
}

// cutLastByte splits s around the last occurrence of sep.
func cutLastByte(s string, sep byte) (before, after string) {
	idx := strings.LastIndexByte(s, sep)
	if idx < 0 {
		return "", ""
	}
	return s[:idx], s[idx+1:]
}

// parseStableID splits a StableID from the right so paths containing colons
// still parse cleanly. Returns false on any malformed ID.
func parseStableID(id string) (parsedStableID, bool) {
	prefix, ordStr := cutLastByte(id, '#')
	if ordStr == "" || ordStr[0] < '1' {
		return parsedStableID{}, false
	}
	ord, err := strconv.Atoi(ordStr)
	if err != nil {
		return parsedStableID{}, false
	}
	fileAndAnchor, typ := cutLastByte(prefix, ':')
	if typ == "" {
		return parsedStableID{}, false
	}
	file, anchor := cutLastByte(fileAndAnchor, ':')
	if file == "" {
		return parsedStableID{}, false
	}
	baseAnchor, _, _ := strings.Cut(anchor, "~")
	return parsedStableID{
		file:       file,
		anchor:     anchor,
		baseAnchor: baseAnchor,
		typ:        typ,
		ordinal:    ord,
	}, true
}

// LoadBaseline reads and validates a baseline file from path. When goModule
// and the file's go_module are both non-empty, they must match.
func LoadBaseline(path, goModule string) (*Baseline, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading baseline %s: %w", path, err)
	}
	var b Baseline
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("parsing baseline %s: %w", path, err)
	}
	if b.SchemaVersion != BaselineSchemaVersion {
		return nil, fmt.Errorf("baseline %s: unsupported schema_version %d (supported: %d)",
			path, b.SchemaVersion, BaselineSchemaVersion)
	}
	if b.GoModule != "" && goModule != "" && b.GoModule != goModule {
		return nil, fmt.Errorf("baseline %s belongs to module %q, current module is %q",
			path, b.GoModule, goModule)
	}
	seen := make(map[string]bool, len(b.Entries))
	for i, e := range b.Entries {
		if _, ok := parseStableID(e.ID); !ok {
			return nil, fmt.Errorf("baseline %s: entry %d has invalid mutant id %q", path, i, e.ID)
		}
		if seen[e.ID] {
			return nil, fmt.Errorf("baseline %s: duplicate mutant id %q", path, e.ID)
		}
		seen[e.ID] = true
	}
	return &b, nil
}

// SaveBaseline writes b to path atomically with deterministic entry ordering
// and git-friendly indented JSON formatting (without HTML-escaping operators
// like <, >, or &).
func SaveBaseline(b *Baseline, path string) error {
	normalized := normalizeBaseline(b)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(normalized)

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".gomutants-baseline-*.tmp")
	if err != nil {
		return err
	}
	return commitBaselineTempFile(tmp, buf.Bytes(), path)
}

func commitBaselineTempFile(tmp *os.File, data []byte, dst string) error {
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	// CreateTemp uses 0600; set 0644 since baseline files are committed to git.
	chmodErr := tmp.Chmod(0o644)
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if err := errors.Join(chmodErr, writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(tmpName, dst)
}

// normalizeBaseline returns a copy of b stamped with BaselineSchemaVersion and
// sorted, deduplicated entries (never nil, so empty baselines serialize as []).
func normalizeBaseline(b *Baseline) Baseline {
	out := Baseline{
		SchemaVersion: BaselineSchemaVersion,
		Entries:       []BaselineEntry{},
	}
	if b == nil {
		return out
	}
	out.GoModule = b.GoModule
	entries := slices.Clone(b.Entries)
	slices.SortFunc(entries, func(a, b BaselineEntry) int {
		return cmp.Compare(a.ID, b.ID)
	})
	for _, e := range entries {
		if len(out.Entries) > 0 && out.Entries[len(out.Entries)-1].ID == e.ID {
			continue
		}
		out.Entries = append(out.Entries, e)
	}
	return out
}

// BaselineEqual reports whether two baselines hold identical normalized state.
func BaselineEqual(a, b *Baseline) bool {
	na := normalizeBaseline(a)
	nb := normalizeBaseline(b)
	return na.GoModule == nb.GoModule && slices.Equal(na.Entries, nb.Entries)
}

type fileAnchor struct {
	file   string
	anchor string
}

type indexedEntry struct {
	entry  BaselineEntry
	parsed parsedStableID
}

type indexedMutant struct {
	mutant mutator.Mutant
	parsed parsedStableID
}

// CompareBaseline matches LIVED mutants against b using two phases:
//  1. Exact StableID match (also verifying stored Original/Replacement tokens
//     when present, so a newly inserted expression that shifts ordinals cannot
//     hijack an older entry's ID; block/clause removal mutators ignore Original
//     and other mutators compare whitespace-normalized tokens).
//  2. Conservative ID-churn detection (only when !opts.PartialScope) for
//     same-function ordinal shifts, repeated-declaration shifts (e.g. inserted
//     func init()), and renamed functions/receivers. All Phase-2 pairings stay
//     in diff.New (failing check mode with exit 10) and are recorded in
//     diff.ChurnMatches. Same-declaration shifts can be refreshed by
//     --baseline-update; function-renamed pairings require --baseline-force.
func CompareBaseline(b *Baseline, mutants []mutator.Mutant, opts BaselineOptions) *BaselineDiff {
	var entries []BaselineEntry
	if b != nil {
		entries = b.Entries
	}
	diff := &BaselineDiff{
		Path:       opts.Path,
		Total:      len(entries),
		MatchedIDs: make(map[string]bool),
	}

	entryByID, baselineAnchors := indexBaselineEntries(entries)
	consumed := make([]bool, len(entries))
	discovered, unmatched := matchExactSurvivors(mutants, opts.SuppressedIDs, entries, entryByID, consumed, diff)
	orphans := classifyUnmatchedEntries(entries, consumed, discovered, opts, diff)

	// Phase 2: conservative ID-churn detection. Under PartialScope,
	// classifyUnmatchedEntries preserves all untouched entries so orphans is
	// always empty and Phase 2 performs no fallback pairing.
	orphans, unmatched = matchOrdinalShift(orphans, unmatched, diff)
	orphans, unmatched = matchRepeatedDeclShift(orphans, unmatched, diff)
	orphans, unmatched = matchRenamedFunc(orphans, unmatched, discovered.anchors, baselineAnchors, diff)

	for _, s := range unmatched {
		diff.New = append(diff.New, s.mutant)
	}
	for _, o := range orphans {
		diff.Resolved = append(diff.Resolved, o.entry)
	}

	sortDiff(diff)
	return diff
}

func indexBaselineEntries(entries []BaselineEntry) (map[string]int, map[fileAnchor]bool) {
	entryByID := make(map[string]int, len(entries))
	anchors := make(map[fileAnchor]bool, len(entries))
	for i, e := range entries {
		entryByID[e.ID] = i
		p, _ := parseStableID(e.ID)
		anchors[fileAnchor{file: p.file, anchor: p.anchor}] = true
	}
	return entryByID, anchors
}

type discoveredIndex struct {
	resolvedIDs map[string]bool
	preserveIDs map[string]bool
	anchors     map[fileAnchor]bool
}

// isBlockRemovalType reports whether typ mutates an entire multi-statement
// block or select clause whose raw Original source text changes on unrelated
// inner edits or formatting. Baseline entries omit Original for these types
// and match on normalized Replacement alone.
func isBlockRemovalType(typ mutator.MutationType) bool {
	switch typ {
	case mutator.BranchIf, mutator.BranchElse, mutator.BranchCase,
		mutator.SelectCaseRemove, mutator.SelectDefaultRemove:
		return true
	default:
		return false
	}
}

// normalizeToken collapses runs of whitespace so gofmt or line-wrapping edits
// do not invalidate baselined expression or statement tokens.
func normalizeToken(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func churnTokens(typ mutator.MutationType, orig, repl string) (string, string) {
	if isBlockRemovalType(typ) {
		return "", normalizeToken(repl)
	}
	return normalizeToken(orig), normalizeToken(repl)
}

// tokensMatch reports whether a baseline entry's stored original/replacement
// tokens match m. Hand-crafted entries that omit both tokens match any mutant;
// block/clause removal mutators compare normalized Replacement alone (ignoring
// edits inside the block); other mutators compare whitespace-normalized tokens.
func tokensMatch(e BaselineEntry, m mutator.Mutant) bool {
	if e.Original == "" && e.Replacement == "" {
		return true
	}
	wantOrig, wantRepl := churnTokens(m.Type, e.Original, e.Replacement)
	gotOrig, gotRepl := churnTokens(m.Type, m.Original, m.Replacement)
	return wantOrig == gotOrig && wantRepl == gotRepl
}

func recordNonLived(m mutator.Mutant, exact bool, discovered *discoveredIndex) {
	if !exact {
		return
	}
	switch m.Status {
	case mutator.StatusInfraError, mutator.StatusNotCovered:
		discovered.preserveIDs[m.StableID] = true
	default:
		discovered.resolvedIDs[m.StableID] = true
	}
}

func matchExactSurvivors(
	mutants []mutator.Mutant,
	suppressedIDs []string,
	entries []BaselineEntry,
	entryByID map[string]int,
	consumed []bool,
	diff *BaselineDiff,
) (discoveredIndex, []indexedMutant) {
	discovered := discoveredIndex{
		resolvedIDs: make(map[string]bool),
		preserveIDs: make(map[string]bool),
		anchors:     make(map[fileAnchor]bool),
	}
	var unmatched []indexedMutant
	for _, m := range mutants {
		p, _ := parseStableID(m.StableID)
		discovered.anchors[fileAnchor{file: p.file, anchor: p.anchor}] = true
		idx, found := entryByID[m.StableID]
		exact := found && tokensMatch(entries[idx], m)
		if m.Status != mutator.StatusLived {
			recordNonLived(m, exact, &discovered)
			continue
		}
		if exact {
			consumed[idx] = true
			diff.Matched = append(diff.Matched, m)
			diff.MatchedIDs[m.StableID] = true
		} else {
			unmatched = append(unmatched, indexedMutant{mutant: m, parsed: p})
		}
	}
	for _, id := range suppressedIDs {
		discovered.resolvedIDs[id] = true
		p, _ := parseStableID(id)
		discovered.anchors[fileAnchor{file: p.file, anchor: p.anchor}] = true
	}
	return discovered, unmatched
}

func classifyUnmatchedEntries(
	entries []BaselineEntry,
	consumed []bool,
	discovered discoveredIndex,
	opts BaselineOptions,
	diff *BaselineDiff,
) []indexedEntry {
	var orphans []indexedEntry
	for i, e := range entries {
		if consumed[i] {
			continue
		}
		if orphan, ok := classifyUnmatchedEntry(e, discovered, opts, diff); ok {
			orphans = append(orphans, orphan)
		}
	}
	return orphans
}

func isTypeOutOfScope(enabled map[string]bool, typ string) bool {
	return enabled != nil && !enabled[typ]
}

func classifyUnmatchedEntry(
	e BaselineEntry,
	discovered discoveredIndex,
	opts BaselineOptions,
	diff *BaselineDiff,
) (indexedEntry, bool) {
	p, ok := parseStableID(e.ID)
	if !ok {
		diff.Resolved = append(diff.Resolved, e)
		return indexedEntry{}, false
	}
	// An INFRA ERROR or NOT COVERED mutant produced no kill verdict: preserve
	// the entry rather than ratcheting it away or letting Phase-2 churn match it.
	if discovered.preserveIDs[e.ID] {
		diff.Preserved = append(diff.Preserved, e)
		return indexedEntry{}, false
	}
	// If the exact ID + tokens still exist in discovery (now KILLED,
	// EQUIVALENT, suppressed, etc.), it did not churn — it was resolved.
	// Checked before PartialScope so explicitly resolved entries under
	// --changed-since or --run-mutant-id are reported accurately.
	if discovered.resolvedIDs[e.ID] {
		diff.Resolved = append(diff.Resolved, e)
		return indexedEntry{}, false
	}
	if opts.PartialScope || isTypeOutOfScope(opts.EnabledTypes, p.typ) {
		diff.Preserved = append(diff.Preserved, e)
		return indexedEntry{}, false
	}
	if !opts.InScopeFiles[p.file] {
		if opts.FileExists != nil && !opts.FileExists(p.file) {
			diff.Resolved = append(diff.Resolved, e)
		} else {
			diff.Preserved = append(diff.Preserved, e)
		}
		return indexedEntry{}, false
	}
	return indexedEntry{entry: e, parsed: p}, true
}

type ordinalShiftKey struct {
	file   string
	anchor string
	typ    string
	orig   string
	repl   string
}

// matchOrdinalShift handles same-function ordinal shifts caused by inserting
// or removing a same-type mutation point earlier in the same declaration (e.g.
// inserting a killed `a * b` shifts a baselined `+` from #1 to #2). Matches
// strictly 1-to-1 per bucket; any ambiguity leaves survivors unmatched.
func matchOrdinalShift(orphans []indexedEntry, survivors []indexedMutant, diff *BaselineDiff) ([]indexedEntry, []indexedMutant) {
	orphanBuckets := make(map[ordinalShiftKey][]int)
	for i, o := range orphans {
		orig, repl := churnTokens(mutator.MutationType(o.parsed.typ), o.entry.Original, o.entry.Replacement)
		k := ordinalShiftKey{
			file:   o.parsed.file,
			anchor: o.parsed.anchor,
			typ:    o.parsed.typ,
			orig:   orig,
			repl:   repl,
		}
		orphanBuckets[k] = append(orphanBuckets[k], i)
	}

	survBuckets := make(map[ordinalShiftKey][]int)
	for i, s := range survivors {
		orig, repl := churnTokens(s.mutant.Type, s.mutant.Original, s.mutant.Replacement)
		k := ordinalShiftKey{
			file:   s.parsed.file,
			anchor: s.parsed.anchor,
			typ:    s.parsed.typ,
			orig:   orig,
			repl:   repl,
		}
		survBuckets[k] = append(survBuckets[k], i)
	}

	usedOrphan := make([]bool, len(orphans))
	usedSurv := make([]bool, len(survivors))
	for k, oIdxs := range orphanBuckets {
		sIdxs := survBuckets[k]
		if len(oIdxs) != 1 || len(sIdxs) != 1 {
			continue
		}
		o := orphans[oIdxs[0]]
		s := survivors[sIdxs[0]]
		if o.parsed.ordinal == s.parsed.ordinal {
			continue
		}
		usedOrphan[oIdxs[0]] = true
		usedSurv[sIdxs[0]] = true
		diff.New = append(diff.New, s.mutant)
		diff.ChurnMatches = append(diff.ChurnMatches, BaselineChurnMatch{
			OldID:  o.entry.ID,
			NewID:  s.mutant.StableID,
			Reason: "ordinal-shift",
		})
	}
	return compactEntries(orphans, usedOrphan), compactMutants(survivors, usedSurv)
}

type repeatShiftKey struct {
	file       string
	baseAnchor string
	typ        string
	ordinal    int
	orig       string
	repl       string
}

// matchRepeatedDeclShift handles repeated declarations whose occurrence suffix
// shifted (e.g. inserting a new func init() turns init -> init~2). Matches
// strictly 1-to-1 per bucket with a consistent per-file 1-to-1 anchor mapping
// so a single declaration cannot split across multiple occurrences; any
// ambiguity leaves survivors unmatched.
func matchRepeatedDeclShift(orphans []indexedEntry, survivors []indexedMutant, diff *BaselineDiff) ([]indexedEntry, []indexedMutant) {
	orphanBuckets := make(map[repeatShiftKey][]int)
	for i, o := range orphans {
		orig, repl := churnTokens(mutator.MutationType(o.parsed.typ), o.entry.Original, o.entry.Replacement)
		k := repeatShiftKey{
			file:       o.parsed.file,
			baseAnchor: o.parsed.baseAnchor,
			typ:        o.parsed.typ,
			ordinal:    o.parsed.ordinal,
			orig:       orig,
			repl:       repl,
		}
		orphanBuckets[k] = append(orphanBuckets[k], i)
	}

	survBuckets := make(map[repeatShiftKey][]int)
	for i, s := range survivors {
		orig, repl := churnTokens(s.mutant.Type, s.mutant.Original, s.mutant.Replacement)
		k := repeatShiftKey{
			file:       s.parsed.file,
			baseAnchor: s.parsed.baseAnchor,
			typ:        s.parsed.typ,
			ordinal:    s.parsed.ordinal,
			orig:       orig,
			repl:       repl,
		}
		survBuckets[k] = append(survBuckets[k], i)
	}

	return applyChurnBuckets(orphans, survivors, orphanBuckets, survBuckets, "repeated-decl-shift", diff)
}

type renameKey struct {
	file    string
	typ     string
	ordinal int
	orig    string
	repl    string
}

type churnCandidate struct {
	orphanIdx int
	survIdx   int
}

// matchRenamedFunc handles a renamed function or receiver type change within
// the same file. Requires:
//   - old anchor no longer appears anywhere in the file's discovered mutants;
//   - new anchor did not exist in the loaded baseline for that file;
//   - strict 1-to-1 match on (file, type, ordinal, original, replacement);
//   - consistent per-file 1-to-1 mapping between old and new anchors.
func matchRenamedFunc(
	orphans []indexedEntry,
	survivors []indexedMutant,
	discoveredAnchors, baselineAnchors map[fileAnchor]bool,
	diff *BaselineDiff,
) ([]indexedEntry, []indexedMutant) {
	orphanBuckets := bucketRenameOrphans(orphans, discoveredAnchors)
	survBuckets := bucketRenameSurvivors(survivors, baselineAnchors)
	return applyChurnBuckets(orphans, survivors, orphanBuckets, survBuckets, "function-renamed", diff)
}

func bucketRenameOrphans(orphans []indexedEntry, discoveredAnchors map[fileAnchor]bool) map[renameKey][]int {
	buckets := make(map[renameKey][]int)
	for i, o := range orphans {
		if o.parsed.anchor == "" || discoveredAnchors[fileAnchor{file: o.parsed.file, anchor: o.parsed.anchor}] {
			continue
		}
		orig, repl := churnTokens(mutator.MutationType(o.parsed.typ), o.entry.Original, o.entry.Replacement)
		k := renameKey{
			file:    o.parsed.file,
			typ:     o.parsed.typ,
			ordinal: o.parsed.ordinal,
			orig:    orig,
			repl:    repl,
		}
		buckets[k] = append(buckets[k], i)
	}
	return buckets
}

func bucketRenameSurvivors(survivors []indexedMutant, baselineAnchors map[fileAnchor]bool) map[renameKey][]int {
	buckets := make(map[renameKey][]int)
	for i, s := range survivors {
		if s.parsed.anchor == "" || baselineAnchors[fileAnchor{file: s.parsed.file, anchor: s.parsed.anchor}] {
			continue
		}
		orig, repl := churnTokens(s.mutant.Type, s.mutant.Original, s.mutant.Replacement)
		k := renameKey{
			file:    s.parsed.file,
			typ:     s.parsed.typ,
			ordinal: s.parsed.ordinal,
			orig:    orig,
			repl:    repl,
		}
		buckets[k] = append(buckets[k], i)
	}
	return buckets
}

func applyChurnBuckets[K comparable](
	orphans []indexedEntry,
	survivors []indexedMutant,
	orphanBuckets, survBuckets map[K][]int,
	reason string,
	diff *BaselineDiff,
) ([]indexedEntry, []indexedMutant) {
	candidates, oldToNew, newToOld := collectChurnCandidates(orphans, survivors, orphanBuckets, survBuckets)

	usedOrphan := make([]bool, len(orphans))
	usedSurv := make([]bool, len(survivors))
	for _, c := range candidates {
		o := orphans[c.orphanIdx]
		s := survivors[c.survIdx]
		oldKey := fileAnchor{file: o.parsed.file, anchor: o.parsed.anchor}
		newKey := fileAnchor{file: s.parsed.file, anchor: s.parsed.anchor}
		// Reject any anchor that maps to/from multiple distinct anchors.
		if len(oldToNew[oldKey]) != 1 || len(newToOld[newKey]) != 1 {
			continue
		}
		usedOrphan[c.orphanIdx] = true
		usedSurv[c.survIdx] = true
		diff.New = append(diff.New, s.mutant)
		diff.ChurnMatches = append(diff.ChurnMatches, BaselineChurnMatch{
			OldID:  o.entry.ID,
			NewID:  s.mutant.StableID,
			Reason: reason,
		})
	}
	return compactEntries(orphans, usedOrphan), compactMutants(survivors, usedSurv)
}

func collectChurnCandidates[K comparable](
	orphans []indexedEntry,
	survivors []indexedMutant,
	orphanBuckets, survBuckets map[K][]int,
) ([]churnCandidate, map[fileAnchor]map[string]bool, map[fileAnchor]map[string]bool) {
	var candidates []churnCandidate
	oldToNew := make(map[fileAnchor]map[string]bool)
	newToOld := make(map[fileAnchor]map[string]bool)
	for k, oIdxs := range orphanBuckets {
		sIdxs := survBuckets[k]
		if len(oIdxs) != 1 || len(sIdxs) != 1 {
			continue
		}
		o := orphans[oIdxs[0]]
		s := survivors[sIdxs[0]]
		if o.parsed.anchor == s.parsed.anchor {
			continue
		}
		candidates = append(candidates, churnCandidate{orphanIdx: oIdxs[0], survIdx: sIdxs[0]})
		addAnchorLink(oldToNew, fileAnchor{file: o.parsed.file, anchor: o.parsed.anchor}, s.parsed.anchor)
		addAnchorLink(newToOld, fileAnchor{file: s.parsed.file, anchor: s.parsed.anchor}, o.parsed.anchor)
	}
	return candidates, oldToNew, newToOld
}

func addAnchorLink(m map[fileAnchor]map[string]bool, key fileAnchor, target string) {
	if m[key] == nil {
		m[key] = make(map[string]bool)
	}
	m[key][target] = true
}

func compactEntries(in []indexedEntry, used []bool) []indexedEntry {
	out := make([]indexedEntry, 0, len(in))
	for i, e := range in {
		if !used[i] {
			out = append(out, e)
		}
	}
	return out
}

func compactMutants(in []indexedMutant, used []bool) []indexedMutant {
	out := make([]indexedMutant, 0, len(in))
	for i, m := range in {
		if !used[i] {
			out = append(out, m)
		}
	}
	return out
}

func sortDiff(diff *BaselineDiff) {
	slices.SortFunc(diff.Matched, func(a, b mutator.Mutant) int {
		return cmp.Compare(a.StableID, b.StableID)
	})
	slices.SortFunc(diff.New, func(a, b mutator.Mutant) int {
		return cmp.Compare(a.StableID, b.StableID)
	})
	slices.SortFunc(diff.Resolved, func(a, b BaselineEntry) int {
		return cmp.Compare(a.ID, b.ID)
	})
	slices.SortFunc(diff.Preserved, func(a, b BaselineEntry) int {
		return cmp.Compare(a.ID, b.ID)
	})
	slices.SortFunc(diff.ChurnMatches, func(a, b BaselineChurnMatch) int {
		return cmp.Compare(a.NewID, b.NewID)
	})
}

func entryFromMutant(m mutator.Mutant) BaselineEntry {
	orig, repl := churnTokens(m.Type, m.Original, m.Replacement)
	return BaselineEntry{
		ID:          m.StableID,
		Original:    orig,
		Replacement: repl,
	}
}

// BuildUpdatedBaseline constructs the next baseline state from diff. Exact
// Matched survivors, out-of-scope Preserved entries, and auto-refreshable
// same-declaration churn pairings (ordinal-shift, repeated-decl-shift) are
// retained; genuinely New survivors and function-renamed pairings are included
// only when acceptNew is true (initial bootstrap or --baseline-force).
func BuildUpdatedBaseline(goModule string, diff *BaselineDiff, acceptNew bool) *Baseline {
	var entries []BaselineEntry
	if diff != nil {
		autoRefresh := churnNewIDSet(diff.ChurnMatches, true)
		for _, m := range diff.Matched {
			entries = append(entries, entryFromMutant(m))
		}
		entries = append(entries, diff.Preserved...)
		for _, m := range diff.New {
			if acceptNew || autoRefresh[m.StableID] {
				entries = append(entries, entryFromMutant(m))
			}
		}
	}
	norm := normalizeBaseline(&Baseline{
		SchemaVersion: BaselineSchemaVersion,
		GoModule:      goModule,
		Entries:       entries,
	})
	return &norm
}
