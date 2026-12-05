package mutator_test

import (
	"testing"

	"github.com/gomutants/gomutants/internal/mutator"
)

func TestCompareMutant(t *testing.T) {
	mk := func(pkg, file string, off int) mutator.Mutant {
		return mutator.Mutant{Pkg: pkg, File: file, StartOffset: off}
	}
	cases := []struct {
		name string
		a, b mutator.Mutant
		want int
	}{
		{"pkg<", mk("a", "z", 9), mk("b", "a", 0), -1},
		{"pkg>", mk("b", "a", 0), mk("a", "z", 9), 1},
		{"file<", mk("a", "a", 9), mk("a", "b", 0), -1},
		{"file>", mk("a", "b", 0), mk("a", "a", 9), 1},
		{"offset<", mk("a", "f", 1), mk("a", "f", 2), -1},
		{"offset>", mk("a", "f", 2), mk("a", "f", 1), 1},
		{"equal", mk("a", "f", 2), mk("a", "f", 2), 0},
	}
	for _, tc := range cases {
		if got := mutator.CompareMutant(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: CompareMutant = %d, want %d", tc.name, got, tc.want)
		}
	}
}
