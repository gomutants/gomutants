//go:build linux

package runner

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func procStatLine(comm string, pgrp, rss int) string {
	return fmt.Sprintf("4242 (%s) S 1 %d 99 0 -1 4194560 100 0 0 0 0 0 0 0 20 0 1 0 12345 2273280 %d "+
		"18446744073709551615 1 1 0 0 0 0 0 0 0 0 0 0 0 17 3 0 0 0 0 0 0 0 0 0 0 0 0 0", comm, pgrp, rss)
}

func TestParseProcStat(t *testing.T) {
	full := procStatLine("sleep", 7, 300)
	fields := strings.Fields(full)
	cases := []struct {
		name     string
		stat     string
		pgid     int
		rssPages int
	}{
		{"real line", full, 7, 300},
		{"comm with spaces and parens", procStatLine("a) (b c", 7, 300), 7, 300},
		{"close paren at index 0", full[strings.IndexByte(full, ')'):], 7, 300},
		{"cut right after rss", strings.Join(fields[:24], " "), 7, 300},
		{"cut right before rss", strings.Join(fields[:23], " "), 0, 0},
		{"non-numeric pgrp", strings.Replace(full, " S 1 7 ", " S 1 x ", 1), 0, 300},
		{"non-numeric rss", strings.Replace(full, " 2273280 300 ", " 2273280 x ", 1), 7, 0},
		{"no close paren", "4242 sleep S 1 7", 0, 0},
		{"empty", "", 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pgid, rss := parseProcStat([]byte(c.stat))
			if pgid != c.pgid || rss != c.rssPages {
				t.Errorf("parseProcStat(%q) = (%d, %d), want (%d, %d)", c.stat, pgid, rss, c.pgid, c.rssPages)
			}
		})
	}
}

func TestParsePss(t *testing.T) {
	const ki = 1 << 10
	cases := []struct {
		name   string
		rollup string
		want   int64
		ok     bool
	}{
		{"real rollup", "Rss: 1176 kB\nPss: 1172 kB\nPss_Anon: 91 kB\n", 1172 * ki, true},
		{"no unit, no trailing newline", "Pss: 42", 42 * ki, true},
		{"only Pss_Anon, no Pss", "Rss: 100 kB\nPss_Anon: 50 kB\n", 0, false},
		{"missing value", "Pss:\n", 0, false},
		{"non-numeric value", "Pss: abc kB\n", 0, false},
		{"indented", "  Pss: 10 kB\n", 0, false},
		{"empty", "", 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, ok := parsePss([]byte(c.rollup)); got != c.want || ok != c.ok {
				t.Errorf("parsePss(%q) = (%d, %v), want (%d, %v)", c.rollup, got, ok, c.want, c.ok)
			}
		})
	}
}

func TestScanGroupRSS(t *testing.T) {
	orig := procRoot
	t.Cleanup(func() { procRoot = orig })

	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("12/stat", procStatLine("go", 7, 100))
	write("12/smaps_rollup", "Rss: 1000 kB\nPss: 400 kB\n")
	write("13/stat", procStatLine("chrome", 7, 80))
	write("13/smaps_rollup", "Rss: 900 kB\nPss: 300 kB\n")
	write("34/stat", procStatLine("pkg.test", 7, 50)) // no smaps_rollup -> falls back to stat RSS
	write("56/stat", procStatLine("other", 8, 1000))  // unwatched
	write("90/stat", procStatLine("zombie", 10, 0))   // watched, 0 pages
	write("2/stat", procStatLine("kthreadd", 0, 0))   // pgrp 0 ignored
	write("self/stat", procStatLine("self", 7, 4000)) // non-pid skipped
	write("cpuinfo", "processor : 0\n")
	if err := os.Mkdir(filepath.Join(root, "78"), 0o755); err != nil {
		t.Fatal(err)
	}
	procRoot = root

	page := int64(os.Getpagesize())
	got, err := scanGroupRSS(map[int]bool{7: true, 10: true})
	want := map[int]int64{7: (400+300)<<10 + 50*page, 10: 0}
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("scanGroupRSS() = (%v, %v), want (%v, nil)", got, err, want)
	}

	procRoot = filepath.Join(root, "cpuinfo")
	if got, err := scanGroupRSS(map[int]bool{7: true}); !errors.Is(err, syscall.ENOTDIR) || got != nil {
		t.Errorf("scanGroupRSS on file = (%v, %v), want (nil, ENOTDIR)", got, err)
	}

	procRoot = filepath.Join(root, "missing")
	if got, err := scanGroupRSS(map[int]bool{7: true}); !errors.Is(err, fs.ErrNotExist) || got != nil {
		t.Errorf("scanGroupRSS missing procfs = (%v, %v), want (nil, ErrNotExist)", got, err)
	}
}

func TestReadProcFileMissingReturnsNil(t *testing.T) {
	var buf bytes.Buffer
	if got := readProcFile(filepath.Join(t.TempDir(), "missing"), &buf); got != nil {
		t.Errorf("readProcFile(missing) = %#v, want nil", got)
	}
}

const sharedMapEnv = "GOMUTANTS_TEST_SHARED_MAP"

func TestSharedMapHelper(t *testing.T) {
	path := os.Getenv(sharedMapEnv)
	if path == "" {
		t.Skip("helper process for TestScanGroupRSSSharedPages")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	b, err := syscall.Mmap(int(f.Fd()), 0, int(st.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	var sum byte
	for i := 0; i < len(b); i += os.Getpagesize() {
		sum += b[i]
	}
	fmt.Println("ready", sum)
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func sharedMapFile(t *testing.T, mib int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "shared.bin")
	data := make([]byte, mib<<20)
	for i := range data {
		data[i] = byte(i*7 + 1)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func startMapGroup(t *testing.T, paths ...string) (pgid int, stop func()) {
	t.Helper()
	var cmds []*exec.Cmd
	var stdins []io.Closer
	stop = func() {
		for _, in := range stdins {
			_ = in.Close()
		}
		for _, cmd := range cmds {
			_ = cmd.Wait()
		}
		cmds, stdins = nil, nil
	}
	t.Cleanup(stop)
	for _, path := range paths {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSharedMapHelper$", "-test.count=1")
		cmd.Env = append(os.Environ(), sharedMapEnv+"="+path)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: pgid}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds, stdins = append(cmds, cmd), append(stdins, stdin)
		if pgid == 0 {
			pgid = cmd.Process.Pid
		}
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if !strings.HasPrefix(line, "ready") {
			t.Fatalf("helper %d didn't map the file: %q, %v", cmd.Process.Pid, line, err)
		}
	}
	rollup, err := os.ReadFile(fmt.Sprintf("/proc/%d/smaps_rollup", pgid))
	if _, ok := parsePss(rollup); !ok {
		t.Skipf("can't read helper's smaps_rollup (%v)", err)
	}
	return pgid, stop
}

func TestScanGroupRSSSharedPages(t *testing.T) {
	const sharedMapProcs, sharedMapMiB = 8, 64
	pgid, _ := startMapGroup(t, slices.Repeat([]string{sharedMapFile(t, sharedMapMiB)}, sharedMapProcs)...)

	got, err := scanGroupRSS(map[int]bool{pgid: true})
	if err != nil {
		t.Fatal(err)
	}
	mib := got[pgid] >> 20
	// Pss counts the shared 64 MiB mapping once across all 8 processes, well
	// below 8×64 = 512 MiB.
	if mib < sharedMapMiB || mib > sharedMapProcs*sharedMapMiB/2 {
		t.Errorf("%d processes sharing %d MiB read %d MiB via Pss, want in [%d, %d]",
			sharedMapProcs, sharedMapMiB, mib, sharedMapMiB, sharedMapProcs*sharedMapMiB/2)
	}
}

func TestScanGroupRSSOwnMappings(t *testing.T) {
	const procs, mib = 4, 64
	paths := make([]string, procs)
	for i := range paths {
		paths[i] = sharedMapFile(t, mib)
	}
	pgid, _ := startMapGroup(t, paths...)

	got, err := scanGroupRSS(map[int]bool{pgid: true})
	if err != nil {
		t.Fatal(err)
	}
	if got[pgid]>>20 < procs*mib {
		t.Errorf("%d processes mapping %d MiB each read %d MiB, want >= %d MiB", procs, mib, got[pgid]>>20, procs*mib)
	}
}
