package discover

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/gomutants/gomutants/internal/mutator"
)

func TestParseShardSpecValid(t *testing.T) {
	cases := []struct {
		raw   string
		index int
		total int
	}{
		{"1/1", 1, 1},
		{"1/4", 1, 4},
		{"2/4", 2, 4},
		{"4/4", 4, 4},
		{"10/25", 10, 25},
	}
	for _, tc := range cases {
		spec, err := ParseShardSpec(tc.raw)
		if err != nil {
			t.Fatalf("ParseShardSpec(%q) unexpected error: %v", tc.raw, err)
		}
		if spec.Index != tc.index || spec.Total != tc.total {
			t.Errorf("ParseShardSpec(%q) = %+v, want {%d %d}", tc.raw, spec, tc.index, tc.total)
		}
		if !spec.Active() {
			t.Errorf("spec %+v should be Active", spec)
		}
		if got := spec.String(); got != tc.raw {
			t.Errorf("String() = %q, want %q", got, tc.raw)
		}
	}
	var zero ShardSpec
	if zero.Active() {
		t.Error("zero ShardSpec should not be Active")
	}
	if zero.String() != "" {
		t.Errorf("zero ShardSpec.String() = %q, want empty", zero.String())
	}
}

func TestParseShardSpecInvalid(t *testing.T) {
	cases := []struct {
		raw     string
		wantSub string
	}{
		{"", "INDEX/TOTAL"},
		{"4", "INDEX/TOTAL"},
		{"0/4", "index"},
		{"-1/4", "index"},
		{"+1/4", "index"},
		{"01/4", "index"},
		{"1a/4", "index"},
		{" 1/4", "index"},
		{"1 /4", "index"},
		{"9999999999999999999999999/4", "index"},
		{"1/0", "total \"0\" must be a positive integer"},
		{"1/-4", "total \"-4\" must be a positive integer"},
		{"1/04", "total \"04\" must be a positive integer"},
		{"1/4b", "total \"4b\" must be a positive integer"},
		{"1/4/2", "total \"4/2\" must be a positive integer"},
		{"1/9999999999999999999999999", "total \"9999999999999999999999999\" must be a positive integer"},
		{"5/4", "exceeds total"},
	}
	for _, tc := range cases {
		_, err := ParseShardSpec(tc.raw)
		if err == nil {
			t.Errorf("ParseShardSpec(%q) succeeded, want error containing %q", tc.raw, tc.wantSub)
			continue
		}
		if !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("ParseShardSpec(%q) error = %q, want substring %q", tc.raw, err.Error(), tc.wantSub)
		}
	}
	if v, ok := parsePositiveInt("0"); v != 0 || ok {
		t.Errorf("parsePositiveInt(\"0\") = (%d, %v), want (0, false)", v, ok)
	}
	if v, ok := parsePositiveInt("01"); v != 0 || ok {
		t.Errorf("parsePositiveInt(\"01\") = (%d, %v), want (0, false)", v, ok)
	}
}

func TestCompareShardOrderAllFields(t *testing.T) {
	base := mutator.Mutant{
		Pkg:         "mod/a",
		RelFile:     "a/x.go",
		File:        "/runner1/a/x.go",
		Line:        10,
		Col:         5,
		Type:        mutator.ArithmeticBase,
		EndOffset:   100,
		Replacement: "-",
		StableID:    "a/x.go:F:ARITHMETIC_BASE#1",
	}

	// Identical except absolute File path -> must compare equal (machine-independent).
	sameOtherRoot := base
	sameOtherRoot.File = "/different/runner/a/x.go"
	if got := CompareShardOrder(base, sameOtherRoot); got != 0 {
		t.Fatalf("CompareShardOrder differing only in absolute File = %d, want 0", got)
	}

	// Each tiebreak field in precedence order must strictly order a < b.
	mutators := []struct {
		name  string
		bump  func(*mutator.Mutant)
	}{
		{"Pkg", func(m *mutator.Mutant) { m.Pkg = "mod/b" }},
		{"RelFile", func(m *mutator.Mutant) { m.RelFile = "a/y.go" }},
		{"Line", func(m *mutator.Mutant) { m.Line = 11 }},
		{"Col", func(m *mutator.Mutant) { m.Col = 6 }},
		{"Type", func(m *mutator.Mutant) { m.Type = mutator.BranchIf }},
		{"EndOffset", func(m *mutator.Mutant) { m.EndOffset = 101 }},
		{"Replacement", func(m *mutator.Mutant) { m.Replacement = "/" }},
		{"StableID", func(m *mutator.Mutant) { m.StableID = "a/x.go:F:ARITHMETIC_BASE#2" }},
	}
	for _, tc := range mutators {
		bigger := base
		tc.bump(&bigger)
		if got := CompareShardOrder(base, bigger); got >= 0 {
			t.Errorf("%s: CompareShardOrder(base, bigger) = %d, want < 0", tc.name, got)
		}
		if got := CompareShardOrder(bigger, base); got <= 0 {
			t.Errorf("%s: CompareShardOrder(bigger, base) = %d, want > 0", tc.name, got)
		}
	}
}

func TestShardRangeAndPartitionMutants(t *testing.T) {
	// Exact range check for N=10, total=4 -> [0,3), [3,6), [6,8), [8,10).
	wantRanges := [][2]int{{0, 3}, {3, 6}, {6, 8}, {8, 10}}
	for i, w := range wantRanges {
		s, e := ShardRange(10, i+1, 4)
		if s != w[0] || e != w[1] {
			t.Errorf("ShardRange(10, %d, 4) = (%d, %d), want (%d, %d)", i+1, s, e, w[0], w[1])
		}
	}

	// Inactive spec returns input unchanged.
	orig := []mutator.Mutant{{StableID: "b"}, {StableID: "a"}}
	if got := PartitionMutants(orig, ShardSpec{}); !slices.Equal(got, orig) {
		t.Fatalf("inactive PartitionMutants modified slice: %+v", got)
	}

	// Exhaustive disjointness, balance, and coverage across (n, total).
	for n := 0; n <= 13; n++ {
		all := makeShardTestMutants(n)
		for total := 1; total <= 6; total++ {
			assertPartitionInvariants(t, all, total)
		}
	}
}

func makeShardTestMutants(n int) []mutator.Mutant {
	all := make([]mutator.Mutant, n)
	for i := range n {
		// Insert in reverse order to verify sorting happens before slicing.
		idx := n - 1 - i
		all[i] = mutator.Mutant{
			Pkg:      fmt.Sprintf("mod/p%02d", idx/3),
			RelFile:  fmt.Sprintf("p%02d/f.go", idx/3),
			Line:     idx + 1,
			StableID: fmt.Sprintf("id#%d", idx),
		}
	}
	return all
}

func assertPartitionInvariants(t *testing.T, all []mutator.Mutant, total int) {
	t.Helper()
	n := len(all)
	var combined []mutator.Mutant
	minSize, maxSize := n+1, -1
	for idx := 1; idx <= total; idx++ {
		part := PartitionMutants(all, ShardSpec{Index: idx, Total: total})
		minSize = min(minSize, len(part))
		maxSize = max(maxSize, len(part))
		combined = append(combined, part...)
	}
	if maxSize-minSize > 1 {
		t.Fatalf("n=%d total=%d unbalanced: min=%d max=%d", n, total, minSize, maxSize)
	}
	if len(combined) != n {
		t.Fatalf("n=%d total=%d combined len=%d, want %d", n, total, len(combined), n)
	}
	// Combined must match all sorted by CompareShardOrder.
	want := slices.Clone(all)
	slices.SortFunc(want, CompareShardOrder)
	if !slices.Equal(combined, want) {
		t.Fatalf("n=%d total=%d combined mismatch", n, total)
	}
}

func TestPartitionSuppressions(t *testing.T) {
	all := []Suppression{
		{Mutant: mutator.Mutant{Pkg: "mod/b", RelFile: "b/b.go", Line: 2, StableID: "b#1"}, Reason: "r2"},
		{Mutant: mutator.Mutant{Pkg: "mod/a", RelFile: "a/a.go", Line: 1, StableID: "a#1"}, Reason: "r1"},
		{Mutant: mutator.Mutant{Pkg: "mod/a", RelFile: "a/a.go", Line: 5, StableID: "a#2"}, Reason: "r3"},
	}

	if got := PartitionSuppressions(all, ShardSpec{}); !slices.Equal(got, all) {
		t.Fatalf("inactive PartitionSuppressions modified slice")
	}

	s1 := PartitionSuppressions(all, ShardSpec{Index: 1, Total: 2})
	s2 := PartitionSuppressions(all, ShardSpec{Index: 2, Total: 2})
	if len(s1) != 2 || len(s2) != 1 {
		t.Fatalf("partition sizes = (%d, %d), want (2, 1)", len(s1), len(s2))
	}
	if s1[0].Mutant.StableID != "a#1" || s1[1].Mutant.StableID != "a#2" || s2[0].Mutant.StableID != "b#1" {
		t.Fatalf("unexpected partition order: s1=%+v s2=%+v", s1, s2)
	}
}

func TestPackagesForMutants(t *testing.T) {
	pkgs := []Package{
		{ImportPath: "mod/a", Dir: "/a"},
		{ImportPath: "mod/b", Dir: "/b"},
		{ImportPath: "mod/c", Dir: "/c"},
	}
	mutants := []mutator.Mutant{
		{Pkg: "mod/c"},
		{Pkg: "mod/a"},
		{Pkg: "mod/c"},
	}
	got := PackagesForMutants(pkgs, mutants)
	if len(got) != 2 || got[0].ImportPath != "mod/a" || got[1].ImportPath != "mod/c" {
		t.Fatalf("PackagesForMutants = %+v, want [mod/a, mod/c]", got)
	}
	if empty := PackagesForMutants(pkgs, nil); len(empty) != 0 {
		t.Fatalf("PackagesForMutants(nil) = %+v, want empty", empty)
	}
}

func TestApplyExcludesDetailed(t *testing.T) {
	ex, err := NewExcluder([]string{`_gen\.go$`})
	if err != nil {
		t.Fatal(err)
	}
	pkgs := []Package{
		{ImportPath: "mod/a", Dir: "/repo/a", GoFiles: []string{"ok.go", "foo_gen.go"}},
		{ImportPath: "mod/b", Dir: "/repo/b", GoFiles: []string{"bar_gen.go"}},
	}
	kept, excluded := ApplyExcludesDetailed(pkgs, ex, "/repo")
	if len(kept) != 1 || kept[0].ImportPath != "mod/a" || !slices.Equal(kept[0].GoFiles, []string{"ok.go"}) {
		t.Fatalf("kept = %+v", kept)
	}
	wantExcl := []string{"a/foo_gen.go", "b/bar_gen.go"}
	if !slices.Equal(excluded, wantExcl) {
		t.Fatalf("excluded = %v, want %v", excluded, wantExcl)
	}
}
