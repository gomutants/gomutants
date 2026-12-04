//go:build !windows && !linux

package runner

import (
	"bytes"
	"os/exec"
	"strconv"
)

// psCommand is the ps binary scanGroupRSS invokes by absolute path so PATH
// overrides in the target project cannot shadow it. Swappable for tests.
var psCommand = "/bin/ps"

// scanGroupRSS lists processes via `ps -A -o pgid=,rss=` and sums RSS in bytes
// for each watched process group.
func scanGroupRSS(watched map[int]bool) (map[int]int64, error) {
	out, err := exec.Command(psCommand, "-A", "-o", "pgid=,rss=").Output()
	if err != nil {
		return nil, err
	}
	return parsePsTable(out, watched), nil
}

// parsePsTable sums RSS (in bytes) for each watched pgid in `ps -A -o pgid=,rss=`
// output. A row whose rss doesn't parse still lists its watched group at 0.
func parsePsTable(out []byte, watched map[int]bool) map[int]int64 {
	table := make(map[int]int64, len(watched))
	for line := range bytes.Lines(out) {
		f := bytes.Fields(line)
		if len(f) != 2 {
			continue
		}
		pgid, err := strconv.Atoi(string(f[0]))
		if err != nil || !watched[pgid] {
			continue
		}
		kb, _ := strconv.Atoi(string(f[1]))
		table[pgid] += int64(kb) * 1024
	}
	return table
}
