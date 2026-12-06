package patch_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/gomutants/gomutants/internal/patch"
)

func TestApplySameLength(t *testing.T) {
	original := []byte("a + b")
	got, err := patch.Apply(original, 2, 3, "-")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "a - b" {
		t.Errorf("got %q, want %q", string(got), "a - b")
	}
}

func TestApplyShorter(t *testing.T) {
	original := []byte("a <= b")
	got, err := patch.Apply(original, 2, 4, "<")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "a < b" {
		t.Errorf("got %q, want %q", string(got), "a < b")
	}
}

func TestApplyLonger(t *testing.T) {
	original := []byte("a < b")
	got, err := patch.Apply(original, 2, 3, "<=")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "a <= b" {
		t.Errorf("got %q, want %q", string(got), "a <= b")
	}
}

func TestApplyBlockReplacement(t *testing.T) {
	original := []byte(`if x > 0 {
		return x
	}`)
	// Replace the block body "{\n\t\treturn x\n\t}" with "{ _ = 0 }"
	got, err := patch.Apply(original, 9, len(original), "{ _ = 0 }")
	if err != nil {
		t.Fatal(err)
	}
	want := "if x > 0 { _ = 0 }"
	if string(got) != want {
		t.Errorf("got %q, want %q", string(got), want)
	}
}

func TestApplyInvalidRange(t *testing.T) {
	original := []byte("hello")

	tests := []struct {
		name       string
		start, end int
	}{
		{"negative start", -1, 3},
		{"end beyond length", 0, 10},
		{"start > end", 3, 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := patch.Apply(original, tt.start, tt.end, "x")
			if err == nil {
				t.Error("expected error, got nil")
			}
		})
	}
}

// Kills CONDITIONALS_BOUNDARY on `start < 0` (start==0 is valid).
func TestApplyStartZero(t *testing.T) {
	original := []byte("hello")
	got, err := patch.Apply(original, 0, 0, "X")
	if err != nil {
		t.Fatalf("Apply with start=0, end=0 should succeed: %v", err)
	}
	if string(got) != "Xhello" {
		t.Errorf("got %q, want %q", string(got), "Xhello")
	}
}

// Kills CONDITIONALS_BOUNDARY on `start > end` (start==end is valid, empty insertion).
func TestApplyStartEqualsEnd(t *testing.T) {
	original := []byte("hello")
	got, err := patch.Apply(original, 2, 2, "XY")
	if err != nil {
		t.Fatalf("Apply with start==end should succeed: %v", err)
	}
	if string(got) != "heXYllo" {
		t.Errorf("got %q, want %q", string(got), "heXYllo")
	}
}

// Kills CONDITIONALS_BOUNDARY on `end > len(original)` (end==len is valid, append to end).
func TestApplyEndAtLength(t *testing.T) {
	original := []byte("hello")
	got, err := patch.Apply(original, 5, 5, "!")
	if err != nil {
		t.Fatalf("Apply with end==len should succeed: %v", err)
	}
	if string(got) != "hello!" {
		t.Errorf("got %q, want %q", string(got), "hello!")
	}
}

// Kills ARITHMETIC_BASE and INVERT_NEGATIVES on the capacity expression at
// patch.go:12. Capacity is a pre-sizing optimization — wrong capacity still
// produces correct output, so behavioral assertions on the returned bytes
// don't catch these mutants. cap(result) is observable: the three appends
// total to exactly the pre-sized capacity, so no grow occurs and cap matches
// the formula exactly. Mutating - to + or + to - changes cap observably.
func TestApplyCapacityIsExact(t *testing.T) {
	original := []byte("abcdef")
	got, err := patch.Apply(original, 1, 4, "X")
	if err != nil {
		t.Fatal(err)
	}
	// len(original) - (end-start) + len(replacement) = 6 - 3 + 1 = 4.
	if want := 4; cap(got) != want {
		t.Errorf("cap(got)=%d, want %d", cap(got), want)
	}
}

func TestApplyDoesNotMutateOriginal(t *testing.T) {
	original := []byte("a + b")
	snapshot := string(original)
	_, err := patch.Apply(original, 2, 3, "-")
	if err != nil {
		t.Fatal(err)
	}
	if string(original) != snapshot {
		t.Error("Apply mutated the original slice")
	}
}

func TestWriteOverlay(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "tmp.go")
	overlayPath := filepath.Join(dir, "overlay.json")
	origFile := "/abs/orig.go"
	content := []byte("package p\n")

	if err := patch.WriteOverlay(srcPath, overlayPath, origFile, content); err != nil {
		t.Fatalf("WriteOverlay: %v", err)
	}
	if runtime.GOOS != "windows" {
		ref := filepath.Join(dir, "ref")
		if err := os.WriteFile(ref, nil, 0o644); err != nil {
			t.Fatalf("write ref: %v", err)
		}
		wantPerm := mustPerm(t, ref)
		if got := mustPerm(t, srcPath); got != wantPerm {
			t.Errorf("srcPath mode = %04o, want %04o", got, wantPerm)
		}
		if got := mustPerm(t, overlayPath); got != wantPerm {
			t.Errorf("overlayPath mode = %04o, want %04o", got, wantPerm)
		}
	}
	gotSrc, err := os.ReadFile(srcPath)
	if err != nil || string(gotSrc) != string(content) {
		t.Errorf("src = (%q, %v), want %q", gotSrc, err, content)
	}
	raw, err := os.ReadFile(overlayPath)
	if err != nil {
		t.Fatalf("reading overlay: %v", err)
	}
	var ov struct {
		Replace map[string]string `json:"Replace"`
	}
	if err := json.Unmarshal(raw, &ov); err != nil {
		t.Fatalf("unmarshal overlay: %v", err)
	}
	if ov.Replace[origFile] != srcPath || len(ov.Replace) != 1 {
		t.Errorf("Replace = %v, want {%q: %q}", ov.Replace, origFile, srcPath)
	}

	// Failing source write returns error and does not write overlay.
	badOverlay := filepath.Join(dir, "should-not-exist.json")
	if err := patch.WriteOverlay(dir, badOverlay, origFile, content); err == nil {
		t.Error("WriteOverlay with directory as srcPath: want error")
	}
	if _, err := os.Stat(badOverlay); err == nil {
		t.Error("overlay written despite srcPath failure")
	}

	// Failing overlay write returns error.
	if err := patch.WriteOverlay(srcPath, dir, origFile, content); err == nil {
		t.Error("WriteOverlay with directory as overlayPath: want error")
	}
}

func mustPerm(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Mode().Perm()
}
