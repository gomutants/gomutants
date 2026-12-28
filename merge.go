package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gomutants/gomutants/internal/cache"
	"github.com/gomutants/gomutants/internal/config"
	"github.com/gomutants/gomutants/internal/report"
)

type mergeOptions struct {
	reportPaths       []string
	output            string
	outputSet         bool
	strykerIn         []string
	strykerOutput     string
	htmlOutput        string
	cacheIn           []string
	cacheOut          string
	annotations       string
	thresholdEfficacy float64
	thresholdMcover   float64
	baseline          string
	baselineUpdate    bool
	baselineForce     bool
	allowIncomplete   bool
	quiet             bool
}

func parseMergeFlags(args []string, out io.Writer) (*mergeOptions, error) {
	o := &mergeOptions{output: config.DefaultOutput}
	fs := flag.NewFlagSet("gomutants merge", flag.ContinueOnError)
	fs.SetOutput(out)

	outputFlag := func(name, usage string) {
		fs.Func(name, usage, func(s string) error {
			o.output = s
			o.outputSet = true
			return nil
		})
	}
	outputFlag("output", "merged JSON report path (default: "+config.DefaultOutput+")")
	outputFlag("o", "merged JSON report path (shorthand)")

	appendCSV := func(name, usage string, dst *[]string) {
		fs.Func(name, usage, func(s string) error {
			*dst = append(*dst, splitAndTrim(s)...)
			return nil
		})
	}
	appendCSV("stryker-in", "shard Stryker v2 JSON report `paths` to merge (repeatable or comma-separated)", &o.strykerIn)
	fs.StringVar(&o.strykerOutput, "stryker-output", "", "write merged Stryker v2 JSON report to this path (requires --stryker-in)")
	fs.StringVar(&o.htmlOutput, "html-output", "", "write merged self-contained interactive HTML report to this path (requires --stryker-in)")
	appendCSV("cache-in", "shard incremental cache `paths` to merge (repeatable or comma-separated)", &o.cacheIn)
	fs.StringVar(&o.cacheOut, "cache-out", "", "write merged incremental cache file to this path (requires --cache-in)")
	fs.StringVar(&o.annotations, "annotations", "", "emit annotations for surviving mutants (values: github)")
	fs.Float64Var(&o.thresholdEfficacy, "threshold-efficacy", 0, "minimum test efficacy %% (KILLED/(KILLED+LIVED)); exit 10 if not met. 0 disables")
	fs.Float64Var(&o.thresholdMcover, "threshold-mcover", 0, "minimum mutant coverage %% ((KILLED+LIVED)/(KILLED+LIVED+NOT_COVERED)); exit 11 if not met. 0 disables")
	fs.StringVar(&o.baseline, "baseline", "", "path to committed baseline file of known surviving mutants; exit 10 only on new survivors")
	fs.BoolVar(&o.baselineUpdate, "baseline-update", false, "create or shrink (ratchet) the --baseline file from merged results")
	fs.BoolVar(&o.baselineForce, "baseline-force", false, "with --baseline-update, allow overwriting the baseline even when new surviving mutants exist")
	fs.BoolVar(&o.allowIncomplete, "allow-incomplete", false, "allow merging a partial set of shards (disables --baseline-update)")
	fs.BoolVar(&o.quiet, "quiet", false, "suppress header and informational lines; only the summary prints")
	fs.BoolVar(&o.quiet, "q", false, "quiet (shorthand)")

	if err := fs.Parse(args); err != nil {
		return nil, usageError(err)
	}
	o.reportPaths = fs.Args()
	if err := validateMergeOptions(o); err != nil {
		return nil, err
	}
	return o, nil
}

func validateMergeOptions(o *mergeOptions) error {
	if len(o.reportPaths) == 0 && len(o.strykerIn) == 0 && len(o.cacheIn) == 0 {
		return usageErrorf("merge requires at least one input report, --stryker-in, or --cache-in")
	}
	switch o.annotations {
	case "", "github":
	default:
		return usageErrorf("--annotations=%q not recognized (supported: github)", o.annotations)
	}
	if err := validateMergeAuxInputs(o); err != nil {
		return err
	}
	if err := validateMergeReportOnlyFlags(o); err != nil {
		return err
	}
	return validateMergeBaselineFlags(o)
}

func validateMergeAuxInputs(o *mergeOptions) error {
	if (o.strykerOutput != "" || o.htmlOutput != "") && len(o.strykerIn) == 0 {
		return usageErrorf("--stryker-output and --html-output require --stryker-in")
	}
	if len(o.strykerIn) > 0 && o.strykerOutput == "" && o.htmlOutput == "" {
		return usageErrorf("--stryker-in requires --stryker-output and/or --html-output")
	}
	if o.cacheOut != "" && len(o.cacheIn) == 0 {
		return usageErrorf("--cache-out requires --cache-in")
	}
	if len(o.cacheIn) > 0 && o.cacheOut == "" {
		return usageErrorf("--cache-in requires --cache-out")
	}
	return nil
}

func validateMergeReportOnlyFlags(o *mergeOptions) error {
	if len(o.reportPaths) > 0 {
		return nil
	}
	if o.outputSet || o.annotations != "" || o.thresholdEfficacy > 0 || o.thresholdMcover > 0 || o.baseline != "" || o.baselineUpdate || o.baselineForce {
		return usageErrorf("--output, --annotations, --threshold-*, and --baseline* require positional JSON report files")
	}
	return nil
}

func validateMergeBaselineFlags(o *mergeOptions) error {
	if o.baselineForce && !o.baselineUpdate {
		return usageErrorf("--baseline-force requires --baseline-update")
	}
	if !o.baselineUpdate {
		return nil
	}
	if o.baseline == "" {
		return usageErrorf("--baseline-update requires --baseline <path>")
	}
	if o.allowIncomplete {
		return usageErrorf("--baseline-update cannot be used with --allow-incomplete: an incomplete shard set cannot rewrite the baseline")
	}
	return nil
}

func runMerge(_ context.Context, args []string) error {
	opts, err := parseMergeFlags(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}

	term := report.NewTerminal(stdout, 0, false, opts.quiet)

	var (
		mergedRes *report.MergeResult
		gate      *baselineGateState
	)
	if len(opts.reportPaths) > 0 {
		mergedRes, gate, err = mergeJSONReports(opts, term)
		if err != nil {
			return err
		}
	}

	if err := mergeStrykerOutputs(opts, term); err != nil {
		return err
	}
	if err := mergeCacheOutputs(opts, term); err != nil {
		return err
	}

	if mergedRes == nil {
		return nil
	}
	warnInfraErrors(stderr, mergedRes.Report)
	if gate != nil {
		if err := gate.check(mergedRes.Report); err != nil {
			return err
		}
	}
	return checkScoreThresholds(mergedRes.Report, opts.thresholdEfficacy, opts.thresholdMcover)
}

func mergeJSONReports(opts *mergeOptions, term *report.Terminal) (*report.MergeResult, *baselineGateState, error) {
	inputs := make([]*report.Report, 0, len(opts.reportPaths))
	for _, p := range opts.reportPaths {
		r, err := report.ReadJSON(p)
		if err != nil {
			return nil, nil, fmt.Errorf("reading report %s: %w", p, err)
		}
		inputs = append(inputs, r)
	}
	res, err := report.MergeReports(inputs, report.MergeOptions{AllowIncomplete: opts.allowIncomplete})
	if err != nil {
		return nil, nil, err
	}

	var gate *baselineGateState
	if opts.baseline != "" {
		gate, err = evaluateMergeBaseline(opts, res, term)
		if err != nil {
			return nil, nil, err
		}
		res.Report.ApplyBaseline(gate.diff)
	}

	term.MergeHeader(effectiveVersion(), len(opts.reportPaths), res.ShardTotal)
	term.Summary(res.Report)
	if gate != nil && gate.showActionHints() {
		term.BaselineNewSurvivors(gate.diff.New, opts.output)
	}
	if gate == nil || gate.showActionHints() {
		term.RecheckHint(res.Report)
	}

	if err := report.WriteJSON(res.Report, opts.output); err != nil {
		return nil, nil, fmt.Errorf("writing merged report: %w", err)
	}
	term.Info("Report: %s", opts.output)

	if opts.annotations == "github" {
		if err := report.WriteGitHubAnnotations(stdout, res.Report); err != nil {
			return nil, nil, fmt.Errorf("writing annotations: %w", err)
		}
	}
	return res, gate, nil
}

func evaluateMergeBaseline(opts *mergeOptions, res *report.MergeResult, term *report.Terminal) (*baselineGateState, error) {
	partial := res.Incomplete || (res.Scope != nil && res.Scope.PartialScope)
	if opts.baselineUpdate && partial {
		return nil, usageErrorf("--baseline-update cannot be used on line-scoped or incomplete shard reports")
	}

	loaded, exists, err := loadMergeBaseline(opts.baseline, res.Report.GoModule, opts.baselineUpdate)
	if err != nil {
		return nil, err
	}

	inScope, enabledTypes, excluded := mergeBaselineScope(res)
	fileExists := mergeBaselineFileExists(res.Report.GoModule, excluded)
	diff := report.CompareBaseline(loaded, res.Mutants, report.BaselineOptions{
		Path:          opts.baseline,
		InScopeFiles:  inScope,
		EnabledTypes:  enabledTypes,
		SuppressedIDs: res.SuppressedIDs,
		PartialScope:  partial,
		FileExists:    fileExists,
	})
	return &baselineGateState{
		path:           opts.baseline,
		goModule:       res.Report.GoModule,
		loadedBaseline: loaded,
		baselineExists: exists,
		diff:           diff,
		update:         opts.baselineUpdate,
		force:          opts.baselineForce,
		term:           term,
	}, nil
}

func loadMergeBaseline(path, goModule string, allowMissing bool) (*report.Baseline, bool, error) {
	b, err := baselineLoadFunc(path, goModule)
	if err == nil {
		return b, true, nil
	}
	if errors.Is(err, os.ErrNotExist) && allowMissing {
		return nil, false, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, usageErrorf("baseline file %s not found (run with --baseline-update to create it)", path)
	}
	return nil, false, usageError(err)
}

func mergeBaselineScope(res *report.MergeResult) (inScope, enabledTypes, excluded map[string]bool) {
	inScope = make(map[string]bool)
	excluded = make(map[string]bool)
	if res.Scope != nil {
		for _, f := range res.Scope.InScopeFiles {
			inScope[f] = true
		}
		for _, f := range res.Scope.ExcludedFiles {
			excluded[f] = true
		}
		if len(res.Scope.EnabledTypes) > 0 {
			enabledTypes = make(map[string]bool, len(res.Scope.EnabledTypes))
			for _, t := range res.Scope.EnabledTypes {
				enabledTypes[t] = true
			}
		}
		return inScope, enabledTypes, excluded
	}
	// Fallback for non-sharded merged reports: infer in-scope files from
	// StableID file prefixes ("rel/file.go:anchor:TYPE#n").
	for _, m := range res.Mutants {
		if file, _, ok := strings.Cut(m.StableID, ":"); ok && file != "" {
			inScope[file] = true
		}
	}
	return inScope, nil, excluded
}

func mergeBaselineFileExists(goModule string, excluded map[string]bool) func(string) bool {
	wd, err := getwdFunc()
	if err != nil {
		return nil
	}
	cwdModule, err := readModuleName(wd)
	if err != nil || (goModule != "" && cwdModule != goModule) {
		return nil
	}
	return func(relSlash string) bool {
		if excluded[relSlash] {
			return false
		}
		_, err := os.Stat(filepath.Join(wd, filepath.FromSlash(relSlash)))
		return err == nil
	}
}

func mergeStrykerOutputs(opts *mergeOptions, term *report.Terminal) error {
	if len(opts.strykerIn) == 0 {
		return nil
	}
	data, err := report.MergeStryker(opts.strykerIn, effectiveVersion())
	if err != nil {
		return err
	}
	if opts.strykerOutput != "" {
		if err := report.WriteStrykerBytes(opts.strykerOutput, data); err != nil {
			return fmt.Errorf("writing merged Stryker report: %w", err)
		}
		term.Info("Stryker report: %s", opts.strykerOutput)
	}
	if opts.htmlOutput != "" {
		if err := report.WriteHTMLBytes(opts.htmlOutput, data); err != nil {
			return fmt.Errorf("writing merged HTML report: %w", err)
		}
		term.Info("HTML report: %s", opts.htmlOutput)
	}
	return nil
}

func mergeCacheOutputs(opts *mergeOptions, term *report.Terminal) error {
	if len(opts.cacheIn) == 0 {
		return nil
	}
	merged, err := cache.MergeFiles(opts.cacheIn)
	if err != nil {
		return err
	}
	if err := cacheSaveFunc(merged, opts.cacheOut); err != nil {
		return fmt.Errorf("writing merged cache: %w", err)
	}
	term.Info("Cache: %s (%d entries)", opts.cacheOut, len(merged.Entries))
	return nil
}
