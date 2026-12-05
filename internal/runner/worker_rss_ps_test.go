//go:build !windows && !linux

package runner

import (
	"errors"
	"maps"
	"os/exec"
	"syscall"
	"testing"
)

func TestParsePsTable(t *testing.T) {
	watched := map[int]bool{1: true, 12: true, 13: true}
	cases := []struct {
		name string
		out  string
		want map[int]int64
	}{
		{"sums watched groups only", "  1 500\n 12 100\n 34 900\n 12 200\n", map[int]int64{1: 500 * 1024, 12: 300 * 1024}},
		{"column padding as ps prints it", "    12     4096\n", map[int]int64{12: 4096 * 1024}},
		{"rows with wrong field count skipped", "12\n12 100 7\n12 50\n", map[int]int64{12: 50 * 1024}},
		{"non-numeric rss reads as 0, group still listed", "12 abc\n13 5\n", map[int]int64{12: 0, 13: 5 * 1024}},
		{"non-numeric pgid skipped", "x 5\n12 1\n", map[int]int64{12: 1024}},
		{"no trailing newline", "12 7", map[int]int64{12: 7 * 1024}},
		{"empty output", "", map[int]int64{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := parsePsTable([]byte(c.out), watched); !maps.Equal(got, c.want) {
				t.Errorf("parsePsTable(%q) = %v, want %v", c.out, got, c.want)
			}
		})
	}
}

func TestScanGroupRSSExecFails(t *testing.T) {
	orig := psCommand
	t.Cleanup(func() { psCommand = orig })
	psCommand = "gomutants-no-such-ps"

	if got, err := scanGroupRSS(map[int]bool{1: true}); !errors.Is(err, exec.ErrNotFound) || got != nil {
		t.Errorf("scanGroupRSS with no ps = (%v, %v), want (nil, exec.ErrNotFound)", got, err)
	}
}

func TestScanGroupRSSRealPs(t *testing.T) {
	self := syscall.Getpgrp()
	got, err := scanGroupRSS(map[int]bool{self: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[self]; !ok {
		t.Errorf("scanGroupRSS did not list own group %d: %v", self, got)
	}
}
