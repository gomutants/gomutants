package gotest

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestGOROOT(t *testing.T) {
	got, err := GOROOT(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(got, "bin")); err != nil || !fi.IsDir() {
		t.Errorf("GOROOT = %q, want a directory with a bin directory: %v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := GOROOT(ctx, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Errorf("GOROOT with cancelled ctx: err = %v, want context.Canceled", err)
	}
	if _, err := GOROOT(context.Background(), filepath.Join(t.TempDir(), "no-such-dir")); err == nil {
		t.Error("GOROOT with nonexistent dir succeeded, want error")
	}
}

func TestBuildFlags(t *testing.T) {
	cases := []struct {
		in, want []string
	}{
		{nil, nil},
		{[]string{"-short", "-rapid.checks=100", "-v"}, nil},
		{[]string{"-race", "--trimpath", "-tags=a,b", "-gcflags", "all=-N"}, []string{"-race", "--trimpath", "-tags=a,b", "-gcflags", "all=-N"}},
		{[]string{"-custom", "x", "-race", "-count", "1", "-ldflags=-s"}, []string{"-race", "-ldflags=-s"}},
		{[]string{"-test.race", "-n", "-cover", "-covermode=atomic"}, nil},
		{[]string{"-race", "-args", "-msan"}, []string{"-race"}},
		{[]string{"-tags", "-args", "-msan"}, []string{"-tags", "-args", "-msan"}},
		{[]string{"--", "-race"}, nil},
		{[]string{"-tags"}, []string{"-tags"}},
		{[]string{"--args", "-race"}, nil},
		{[]string{"xrace", "-race"}, []string{"-race"}},
	}
	for _, c := range cases {
		if got := BuildFlags(c.in); !slices.Equal(got, c.want) {
			t.Errorf("BuildFlags(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestParseTestBinaryArgs(t *testing.T) {
	plain := "GOROOT='/go' /go/pkg/tool/link -o $WORK/b001/a.test -importcfg $WORK/b001/importcfg.link\n" +
		"go tool buildid -w $WORK/b001/a.test # internal\n" +
		"$WORK/b001/a.test -test.testlogfile=$WORK/b001/testlog.txt -test.paniconexit0 -test.gocoverdir=$WORK/b001/gocoverdir -test.timeout=10m0s -test.short=true -update -foo\n" +
		"rm -rf $WORK/b001/\n"
	jsonFramed := `{"ImportPath":"m/a.test","Action":"build-output","Output":"GOROOT='/go' link -o $WORK/b001/a.test\n"}` + "\n" +
		`{"ImportPath":"m/a","Action":"build-output","Output":"$WORK/b001/a.test -test.paniconexit0 -test.v=test2json -test.timeout=10m0s\n"}` + "\n"
	cases := []struct {
		name, out string
		want      []string
	}{
		{"plain", plain, []string{"-test.paniconexit0", "-test.short=true", "-update", "-foo"}},
		{"json", jsonFramed, []string{"-test.paniconexit0"}},
		{"windows", `$WORK\b001\a.test.exe -test.short=true` + "\n", []string{"-test.short=true"}},
		{"not a test binary", "$WORK/b001/tool -x\n$WORK/b001/a.test -test.v=true\n", []string{"-test.v=true"}},
		{"not in $WORK", "cp ./a.test x\n./a.test -bogus\n$WORK/b001/a.test -test.v=true\n", []string{"-test.v=true"}},
	}
	for _, c := range cases {
		got, err := parseTestBinaryArgs(c.out)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: parseTestBinaryArgs = (%q, %v), want %q", c.name, got, err, c.want)
		}
	}
	if _, err := parseTestBinaryArgs("\nrm -rf $WORK\n"); err == nil {
		t.Error("output without a test binary command: want an error")
	}
}

func TestBinaryArgs(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":      "module testmod\n\ngo 1.26\n",
		"add.go":      "package testmod\n\nfunc Add(a, b int) int { return a + b }\n",
		"add_test.go": "package testmod\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) { _ = Add(1, 2) }\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	goroot, err := GOROOT(context.Background(), dir)
	if err != nil {
		t.Fatalf("GOROOT: %v", err)
	}
	want := []string{"-test.paniconexit0", "-test.short=true", "-test.cpu=2", "-foo"}
	for _, tc := range []struct {
		name   string
		goroot string
	}{
		{"explicit goroot", goroot},
		{"empty goroot falls back", ""},
	} {
		got, err := BinaryArgs(context.Background(), dir, tc.goroot, "testmod", "", []string{"-short", "-cpu", "2", "-race", "-args", "-foo"})
		if err != nil {
			t.Fatalf("%s: BinaryArgs: %v", tc.name, err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: BinaryArgs = %q, want %q", tc.name, got, want)
		}
	}
	if _, err := BinaryArgs(context.Background(), dir, filepath.Join(t.TempDir(), "no-such-goroot"), "testmod", "", nil); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("BinaryArgs with bogus goroot: err = %v, want wrapped os.ErrNotExist", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := BinaryArgs(ctx, dir, "", "testmod", "", nil); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "GOROOT") {
		t.Errorf("BinaryArgs with cancelled ctx and empty goroot: err = %v, want GOROOT context.Canceled", err)
	}
}

func TestBinaryArgsForwardsTags(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":        "module gated\n\ngo 1.26\n",
		"gated_test.go": "//go:build mytag\n\npackage gated\n\nimport \"testing\"\n\nfunc TestGated(t *testing.T) {}\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	_, err := BinaryArgs(context.Background(), dir, "", "gated", "", []string{"-short"})
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("BinaryArgs without tags: err = %v, want wrapped *exec.ExitError", err)
	}
	got, err := BinaryArgs(context.Background(), dir, "", "gated", "mytag", []string{"-short"})
	if err != nil || !slices.Contains(got, "-test.short=true") {
		t.Errorf("BinaryArgs with mytag = (%q, %v), want -test.short=true", got, err)
	}
}

func TestBinaryEnv(t *testing.T) {
	last := func(env []string, key string) (string, int) {
		val, n := "", 0
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, key+"="); ok {
				val, n = v, n+1
			}
		}
		return val, n
	}
	goroot, dir := filepath.Join("g", "root"), filepath.Join("pkg", "dir")
	bin := filepath.Join(goroot, "bin")
	sep := string(os.PathListSeparator)

	t.Setenv("PATH", "first"+sep+"second")
	env := BinaryEnv(dir, goroot)
	if got, _ := last(env, "PATH"); got != bin+sep+"first"+sep+"second" {
		t.Errorf("PATH = %q, want GOROOT/bin before inherited PATH", got)
	}
	if got, _ := last(env, "PWD"); got != dir {
		t.Errorf("PWD = %q, want %q", got, dir)
	}
	if _, n := last(env, "PATH"); n != 2 {
		t.Errorf("PATH set %d times, want inherited plus ours", n)
	}

	if got, n := last(BinaryEnv(dir, ""), "PATH"); got != "first"+sep+"second" || n != 1 {
		t.Errorf("no GOROOT: PATH = %q (set %d times), want left alone", got, n)
	}

	t.Setenv("PATH", "")
	if got, _ := last(BinaryEnv(dir, goroot), "PATH"); got != bin {
		t.Errorf("empty PATH: PATH = %q, want GOROOT/bin alone", got)
	}
}

func TestRunPattern(t *testing.T) {
	tests := []struct {
		input []string
		want  string
	}{
		{nil, ""},
		{[]string{}, ""},
		{[]string{"TestA"}, "^(TestA)$"},
		{[]string{"TestA", "TestB"}, "^(TestA|TestB)$"},
		{[]string{"TestSpecial.Name"}, `^(TestSpecial\.Name)$`},
	}
	for _, tc := range tests {
		if got := RunPattern(tc.input); got != tc.want {
			t.Errorf("RunPattern(%v) = %q, want %q", tc.input, got, tc.want)
		}
	}
}
