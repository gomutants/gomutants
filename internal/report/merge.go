package report

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/gomutants/gomutants/internal/mutator"
)

// MergeOptions configures MergeReports validation behavior.
type MergeOptions struct {
	// AllowIncomplete permits merging a subset of shards when some indices in
	// 1..Total are missing. Callers should treat Incomplete results as partial
	// scope for baseline evaluation and refuse --baseline-update.
	AllowIncomplete bool
}

// MergeResult is the combined output of MergeReports along with aggregated
// scope metadata carried over from sharded inputs.
type MergeResult struct {
	Report        *Report
	Mutants       []mutator.Mutant
	SuppressedIDs []string
	Scope         *ShardScopeReport
	Incomplete    bool
	ShardTotal    int
	ShardIndices  []int
}

// MergeReports combines multiple gomutants JSON reports (either a set of
// sharded reports or independent non-sharded reports) into one unified Report
// whose schema and metrics match an unsharded run.
func MergeReports(reports []*Report, opts MergeOptions) (*MergeResult, error) {
	if len(reports) == 0 {
		return nil, fmt.Errorf("no reports provided to merge")
	}

	goModule, err := validateMergeModules(reports)
	if err != nil {
		return nil, err
	}
	meta, err := validateShardMetadata(reports, opts)
	if err != nil {
		return nil, err
	}
	files, err := mergeFiles(reports)
	if err != nil {
		return nil, err
	}

	merged := buildMergedReport(goModule, files, reports)
	return &MergeResult{
		Report:        merged,
		Mutants:       MutantsFromReport(merged),
		SuppressedIDs: collectSuppressedIDs(reports),
		Scope:         meta.scope,
		Incomplete:    meta.incomplete,
		ShardTotal:    meta.total,
		ShardIndices:  meta.indices,
	}, nil
}

type validatedShardMeta struct {
	scope      *ShardScopeReport
	indices    []int
	total      int
	incomplete bool
}

func validateMergeModules(reports []*Report) (string, error) {
	var goModule string
	for _, r := range reports {
		if r.GoModule == "" {
			continue
		}
		if goModule == "" {
			goModule = r.GoModule
			continue
		}
		if r.GoModule != goModule {
			return "", fmt.Errorf("cannot merge reports from different modules: %q vs %q", goModule, r.GoModule)
		}
	}
	return goModule, nil
}

func validateShardMetadata(reports []*Report, opts MergeOptions) (validatedShardMeta, error) {
	shardedCount := 0
	for _, r := range reports {
		if r.Shard != nil {
			shardedCount++
		}
	}
	if shardedCount == 0 {
		return validatedShardMeta{}, nil
	}
	if shardedCount != len(reports) {
		return validatedShardMeta{}, fmt.Errorf("cannot mix sharded and unsharded reports (%d sharded, %d unsharded)",
			shardedCount, len(reports)-shardedCount)
	}

	total := reports[0].Shard.Total
	scope := reports[0].ShardScope
	seen := make(map[int]bool, len(reports))
	indices := make([]int, 0, len(reports))
	for _, r := range reports {
		s := r.Shard
		if s.Index < 1 || s.Index > s.Total {
			return validatedShardMeta{}, fmt.Errorf("invalid shard metadata %d/%d", s.Index, s.Total)
		}
		if s.Total != total {
			return validatedShardMeta{}, fmt.Errorf("mismatched shard total: %d vs %d", total, s.Total)
		}
		if seen[s.Index] {
			return validatedShardMeta{}, fmt.Errorf("duplicate shard index %d/%d", s.Index, total)
		}
		if !shardScopesEqual(scope, r.ShardScope) {
			return validatedShardMeta{}, fmt.Errorf("mismatched shard scope between shard %d/%d and shard %d/%d (ensure all shards ran with identical targets and filters)",
				reports[0].Shard.Index, total, s.Index, total)
		}
		seen[s.Index] = true
		indices = append(indices, s.Index)
	}
	slices.Sort(indices)

	var missing []int
	for i := 1; i <= total; i++ {
		if !seen[i] {
			missing = append(missing, i)
		}
	}
	incomplete := false
	if len(missing) > 0 {
		if !opts.AllowIncomplete {
			return validatedShardMeta{}, fmt.Errorf("missing shard(s) %v of %d (pass --allow-incomplete to merge partial shards)", missing, total)
		}
		incomplete = true
	}
	return validatedShardMeta{
		scope:      scope,
		indices:    indices,
		total:      total,
		incomplete: incomplete,
	}, nil
}

func shardScopesEqual(a, b *ShardScopeReport) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.PartialScope == b.PartialScope &&
		slices.Equal(a.InScopeFiles, b.InScopeFiles) &&
		slices.Equal(a.ExcludedFiles, b.ExcludedFiles) &&
		slices.Equal(a.EnabledTypes, b.EnabledTypes)
}

func mergeFiles(reports []*Report) ([]FileReport, error) {
	byFile := make(map[string][]MutationReport)
	seenIDs := make(map[string]bool)
	for _, r := range reports {
		for _, f := range r.Files {
			for _, m := range f.Mutations {
				if m.ID != "" {
					if seenIDs[m.ID] {
						return nil, fmt.Errorf("duplicate mutant id %q across input reports", m.ID)
					}
					seenIDs[m.ID] = true
				}
				m.Baselined = false
				byFile[f.FileName] = append(byFile[f.FileName], m)
			}
		}
	}

	files := make([]FileReport, 0, len(byFile))
	for name, muts := range byFile {
		slices.SortStableFunc(muts, func(a, b MutationReport) int {
			return cmp.Or(
				cmp.Compare(a.Line, b.Line),
				cmp.Compare(a.Column, b.Column),
				cmp.Compare(a.Type, b.Type),
				cmp.Compare(a.ID, b.ID),
			)
		})
		files = append(files, FileReport{FileName: name, Mutations: muts})
	}
	slices.SortFunc(files, func(a, b FileReport) int {
		return cmp.Compare(a.FileName, b.FileName)
	})
	return files, nil
}

func buildMergedReport(goModule string, files []FileReport, reports []*Report) *Report {
	merged := &Report{
		GoModule:          goModule,
		Files:             files,
		MutatorStatistics: make(map[string]int),
	}

	for _, f := range files {
		for _, m := range f.Mutations {
			status := ParseStatus(m.Status)
			merged.MutantsTotal++
			merged.countStatus(status)
			if status != mutator.StatusNotCovered {
				merged.MutatorStatistics[strings.ToLower(m.Type)]++
			}
		}
	}

	for _, r := range reports {
		merged.MutantsCached += r.MutantsCached
		merged.MutantsRechecked += r.MutantsRechecked
		merged.MutantsRecheckKilled += r.MutantsRecheckKilled
		merged.MutantsSuppressed += r.MutantsSuppressed
		merged.MutantsSuppressedByCalls += r.MutantsSuppressedByCalls
		merged.ElapsedTime = max(merged.ElapsedTime, r.ElapsedTime)
	}

	merged.TestEfficacy = pct(merged.MutantsKilled, merged.MutantsKilled+merged.MutantsLived)
	merged.MutationsCoverage = pct(merged.MutantsTotal-merged.MutantsNotCovered, merged.MutantsTotal)
	return merged
}

func collectSuppressedIDs(reports []*Report) []string {
	var all []string
	for _, r := range reports {
		all = append(all, r.SuppressedIDs...)
	}
	slices.Sort(all)
	return slices.Compact(all)
}
