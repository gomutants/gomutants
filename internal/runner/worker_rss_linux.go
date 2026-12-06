//go:build linux

package runner

import (
	"bytes"
	"os"
	"strconv"
)

// procRoot is the procfs mount scanGroupRSS reads; swappable for tests.
var procRoot = "/proc"

// scanGroupRSS scans /proc/<pid>/stat to group watched processes by pgid, then
// sums each process's Pss from /proc/<pid>/smaps_rollup (counting shared pages
// proportionally across processes in the group, issue #127), falling back to
// stat RSS when smaps_rollup is missing or unreadable.
func scanGroupRSS(watched map[int]bool) (map[int]int64, error) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, err
	}

	page := int64(os.Getpagesize())
	type proc struct {
		pid string
		rss int64
	}
	byGroup := make(map[int][]proc, len(watched))
	var buf bytes.Buffer
	for _, entry := range entries {
		if name := entry.Name(); name[0] <= '9' {
			pgid, rssPages := parseProcStat(readProcFile(procRoot+"/"+name+"/stat", &buf))
			if watched[pgid] {
				byGroup[pgid] = append(byGroup[pgid], proc{pid: name, rss: int64(rssPages) * page})
			}
		}
	}

	table := make(map[int]int64, len(byGroup))
	for pgid, procs := range byGroup {
		var total int64
		for _, p := range procs {
			if pss, ok := parsePss(readProcFile(procRoot+"/"+p.pid+"/smaps_rollup", &buf)); ok {
				total += pss
			} else {
				total += p.rss
			}
		}
		table[pgid] = total
	}
	return table, nil
}

// parsePss returns the Pss value from /proc/<pid>/smaps_rollup in bytes.
func parsePss(rollup []byte) (int64, bool) {
	for line := range bytes.Lines(rollup) {
		rest, ok := bytes.CutPrefix(line, []byte("Pss:"))
		if !ok {
			continue
		}
		f := bytes.Fields(rest)
		if len(f) == 0 {
			return 0, false
		}
		kb, err := strconv.Atoi(string(f[0]))
		if err != nil {
			return 0, false
		}
		return int64(kb) << 10, true
	}
	return 0, false
}

func readProcFile(path string, buf *bytes.Buffer) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	buf.Reset()
	_, _ = buf.ReadFrom(f)
	_ = f.Close()
	return buf.Bytes()
}

// parseProcStat returns the pgrp (field 5) and rss in pages (field 24) from a
// /proc/<pid>/stat line, or zeros if malformed.
func parseProcStat(stat []byte) (pgid, rssPages int) {
	i := bytes.LastIndexByte(stat, ')')
	if i < 0 {
		return 0, 0
	}
	f := bytes.Fields(stat[i:]) // f[0] is ")", f[n] is field n+2
	if len(f) < 23 {
		return 0, 0
	}
	pgid, _ = strconv.Atoi(string(f[3]))      // field 5, pgrp
	rssPages, _ = strconv.Atoi(string(f[22])) // field 24, rss
	return pgid, rssPages
}
