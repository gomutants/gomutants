package discover

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/gomutants/gomutants/internal/mutator"
)

// ShardSpec identifies one 1-based slice of a sharded mutation run.
// A zero-valued ShardSpec is inactive (unsharded run).
type ShardSpec struct {
	Index int // 1-based shard index (1..Total)
	Total int // total shard count (>= 1)
}

// Active reports whether sharding is enabled.
func (s ShardSpec) Active() bool {
	return s.Total > 0
}

// String renders s as "INDEX/TOTAL", or "" when inactive.
func (s ShardSpec) String() string {
	if !s.Active() {
		return ""
	}
	return fmt.Sprintf("%d/%d", s.Index, s.Total)
}

// ParseShardSpec parses a shard specifier of the form "INDEX/TOTAL"
// (1-based positive base-10 integers, with 1 <= INDEX <= TOTAL).
func ParseShardSpec(raw string) (ShardSpec, error) {
	idxStr, totStr, ok := strings.Cut(raw, "/")
	if !ok {
		return ShardSpec{}, fmt.Errorf("invalid shard %q: want INDEX/TOTAL (e.g. 1/4)", raw)
	}
	idx, ok := parsePositiveInt(idxStr)
	if !ok {
		return ShardSpec{}, fmt.Errorf("invalid shard %q: index %q must be a positive integer", raw, idxStr)
	}
	tot, ok := parsePositiveInt(totStr)
	if !ok {
		return ShardSpec{}, fmt.Errorf("invalid shard %q: total %q must be a positive integer", raw, totStr)
	}
	if idx > tot {
		return ShardSpec{}, fmt.Errorf("invalid shard %q: index %d exceeds total %d", raw, idx, tot)
	}
	return ShardSpec{Index: idx, Total: tot}, nil
}

func parsePositiveInt(s string) (int, bool) {
	v, _ := strconv.Atoi(s)
	if v <= 0 || strconv.Itoa(v) != s {
		return 0, false
	}
	return v, true
}

// CompareShardOrder defines a machine-independent total order over mutants
// grouped strictly by package, then relative file and source position.
// Avoiding absolute paths ensures runners with different workspace roots
// partition identically, and grouping by package preserves Go build-cache
// locality and enables per-shard setup pruning.
func CompareShardOrder(a, b mutator.Mutant) int {
	return cmp.Or(
		cmp.Compare(a.Pkg, b.Pkg),
		cmp.Compare(a.RelFile, b.RelFile),
		cmp.Compare(a.Line, b.Line),
		cmp.Compare(a.Col, b.Col),
		cmp.Compare(a.Type, b.Type),
		cmp.Compare(a.EndOffset, b.EndOffset),
		cmp.Compare(a.Replacement, b.Replacement),
		cmp.Compare(a.StableID, b.StableID),
	)
}

// ShardRange returns the half-open slice bounds [start, end) assigned to
// 1-based shard index out of total shards for n items. The first n%total
// shards get n/total+1 items and the rest get n/total items.
func ShardRange(n, index, total int) (start, end int) {
	base := n / total
	rem := n % total
	i := index - 1
	if i < rem {
		start = i * (base + 1)
		return start, start + base + 1
	}
	start = rem*(base+1) + (i-rem)*base
	return start, start + base
}

// PartitionMutants returns the deterministic contiguous slice of mutants
// belonging to spec. Returns mutants unchanged when spec is inactive.
func PartitionMutants(mutants []mutator.Mutant, spec ShardSpec) []mutator.Mutant {
	if !spec.Active() {
		return mutants
	}
	sorted := slices.Clone(mutants)
	slices.SortFunc(sorted, CompareShardOrder)
	start, end := ShardRange(len(sorted), spec.Index, spec.Total)
	return slices.Clone(sorted[start:end])
}

// PartitionSuppressions returns the deterministic contiguous slice of
// suppressions belonging to spec. Partitioning suppressions alongside mutants
// ensures summing MutantsSuppressed across shards equals an unsharded run.
func PartitionSuppressions(suppressed []Suppression, spec ShardSpec) []Suppression {
	if !spec.Active() {
		return suppressed
	}
	sorted := slices.Clone(suppressed)
	slices.SortFunc(sorted, func(a, b Suppression) int {
		return CompareShardOrder(a.Mutant, b.Mutant)
	})
	start, end := ShardRange(len(sorted), spec.Index, spec.Total)
	return slices.Clone(sorted[start:end])
}

// PackagesForMutants filters pkgs to the subset whose ImportPath appears in
// mutants, preserving pkgs' original order.
func PackagesForMutants(pkgs []Package, mutants []mutator.Mutant) []Package {
	wanted := make(map[string]bool)
	for _, m := range mutants {
		wanted[m.Pkg] = true
	}
	var out []Package
	for _, p := range pkgs {
		if wanted[p.ImportPath] {
			out = append(out, p)
		}
	}
	return out
}
