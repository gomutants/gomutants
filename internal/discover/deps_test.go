package discover

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gomutants/gomutants/internal/gotest"
)

func decodeTestDeps(r io.Reader) (*PackageDeps, error) {
	entries, err := decodeGoList(r)
	if err != nil {
		return nil, err
	}
	return buildPackageDeps(entries), nil
}

func testGOROOT(t *testing.T, dir string) string {
	t.Helper()
	goroot, err := gotest.GOROOT(context.Background(), dir)
	if err != nil {
		t.Fatalf("gotest.GOROOT: %v", err)
	}
	return goroot
}

func TestResolveDeps_Integration(t *testing.T) {
	root := t.TempDir()
	// Resolve symlinks (e.g. /var → /private/var on macOS) so expected paths
	// match what `go list` reports in Dir.
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}

	modDir := filepath.Join(root, "app")
	repDir := filepath.Join(root, "localrep")

	writeFiles := func(base string, files map[string]string) {
		t.Helper()
		for rel, content := range files {
			p := filepath.Join(base, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	writeFiles(repDir, map[string]string{
		"go.mod": "module example.invalid/localrep\n\ngo 1.26\n",
		"rep.go": "package localrep\n\nfunc Tag() string { return \"rep\" }\n",
	})

	writeFiles(modDir, map[string]string{
		"go.mod": "module example.invalid/depsapp\n\ngo 1.26\n\n" +
			"require example.invalid/localrep v0.0.0\n\n" +
			"replace example.invalid/localrep => ../localrep\n",
		"leaf/leaf.go": "package leaf\n\nimport _ \"embed\"\n\n" +
			"//go:embed data.txt\nvar Data string\n\nfunc Value() int { return 1 }\n",
		"leaf/data.txt": "payload\n",
		"mid/mid.go": "package mid\n\nimport (\n\t\"example.invalid/depsapp/leaf\"\n\t\"example.invalid/localrep\"\n)\n\n" +
			"func Call() string { _ = leaf.Value(); return localrep.Tag() }\n",
		"testutil/util.go": "package testutil\n\nfunc OK() bool { return true }\n",
		"consumer/consumer_test.go": "package consumer_test\n\nimport (\n\t\"testing\"\n\t\"example.invalid/depsapp/mid\"\n\t\"example.invalid/depsapp/testutil\"\n)\n\n" +
			"func TestAll(t *testing.T) { _ = mid.Call(); _ = testutil.OK() }\n",
		"tagged/tagged.go": "//go:build mytag\n\npackage tagged\n\nimport \"example.invalid/depsapp/leaf\"\n\nfunc Tagged() int { return leaf.Value() }\n",
	})

	goroot := testGOROOT(t, modDir)
	deps, err := ResolveDeps(context.Background(), modDir, goroot, []string{"./consumer", "./mid"}, "")
	if err != nil {
		t.Fatalf("ResolveDeps: %v", err)
	}

	leafDir := filepath.Join(modDir, "leaf")
	midDir := filepath.Join(modDir, "mid")
	consumerDir := filepath.Join(modDir, "consumer")
	utilDir := filepath.Join(modDir, "testutil")

	wantMidProd := []string{leafDir, repDir}
	slices.Sort(wantMidProd)
	if !slices.Equal(deps.ProdDeps[midDir], wantMidProd) {
		t.Errorf("ProdDeps[mid] = %v, want %v", deps.ProdDeps[midDir], wantMidProd)
	}
	// consumer has no production files — synthetic consumer.test must not
	// leak test imports into ProdDeps.
	if got := deps.ProdDeps[consumerDir]; len(got) != 0 {
		t.Errorf("ProdDeps[consumer] = %v, want empty", got)
	}

	wantConsumerTest := []string{leafDir, midDir, utilDir, repDir}
	slices.Sort(wantConsumerTest)
	if !slices.Equal(deps.TestDeps[consumerDir], wantConsumerTest) {
		t.Errorf("TestDeps[consumer] = %v, want %v", deps.TestDeps[consumerDir], wantConsumerTest)
	}
	if !slices.Equal(deps.EmbedFiles[leafDir], []string{"data.txt"}) {
		t.Errorf("EmbedFiles[leaf] = %v, want [data.txt]", deps.EmbedFiles[leafDir])
	}

	// Verify -tags forwarding: ./tagged fails without mytag and resolves with it.
	if _, err := ResolveDeps(context.Background(), modDir, goroot, []string{"./tagged"}, ""); err == nil {
		t.Error("ResolveDeps without tags: expected error for build-excluded package")
	}
	taggedDeps, err := ResolveDeps(context.Background(), modDir, goroot, []string{"./tagged"}, "mytag")
	if err != nil {
		t.Fatalf("ResolveDeps with tags=mytag: %v", err)
	}
	taggedDir := filepath.Join(modDir, "tagged")
	if !slices.Equal(taggedDeps.ProdDeps[taggedDir], []string{leafDir}) {
		t.Errorf("ProdDeps[tagged] = %v, want [%s]", taggedDeps.ProdDeps[taggedDir], leafDir)
	}
}

func TestResolveDeps_Error(t *testing.T) {
	dir := t.TempDir()
	_, err := ResolveDeps(context.Background(), dir, testGOROOT(t, dir), []string{"definitely/nonexistent/pkg/zzz"}, "")
	if err == nil {
		t.Fatal("expected error for nonexistent package")
	}
	if !strings.Contains(err.Error(), "go list deps:") {
		t.Errorf("err = %v, want 'go list deps:' prefix", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("err = %v, expected wrapped underlying error (%%w)", err)
	}
	// Stderr from `go list` must be included in the error message.
	if !strings.Contains(err.Error(), "definitely/nonexistent/pkg/zzz") && !strings.Contains(err.Error(), "go.mod") {
		t.Errorf("err = %v, expected go list stderr details", err)
	}
}

func TestDecodeGoListDeps_Errors(t *testing.T) {
	t.Run("malformed JSON", func(t *testing.T) {
		_, err := decodeTestDeps(strings.NewReader("{bad"))
		if err == nil {
			t.Fatal("expected error on malformed JSON")
		}
		if errors.Unwrap(err) == nil {
			t.Errorf("err = %v, expected wrapped decode error (%%w)", err)
		}
	})
	t.Run("package error field", func(t *testing.T) {
		raw := `{"ImportPath":"m/bad","Error":{"Err":"broken import"}}`
		_, err := decodeTestDeps(strings.NewReader(raw))
		if err == nil || !strings.Contains(err.Error(), "m/bad") || !strings.Contains(err.Error(), "broken import") {
			t.Fatalf("err = %v, want package import path and error message", err)
		}
	})
}

func TestDecodeGoListDeps_FilteringAndNormalization(t *testing.T) {
	stream := strings.Join([]string{
		// Test variant for unknown/non-local package placed FIRST so
		// continue→break skips all subsequent entries/testEntries.
		`{"Dir":"/cache/yaml","ImportPath":"gopkg.in/yaml.v3 [gopkg.in/yaml.v3.test]","ForTest":"gopkg.in/yaml.v3","Deps":["m/leaf"]}`,
		// Standard library: skipped.
		`{"Dir":"/std/fmt","ImportPath":"fmt","Standard":true,"Module":{"Main":true}}`,
		// Empty dir: skipped (and referenced in target.Deps so keeping it would leak "").
		`{"Dir":"","ImportPath":"m/nodir","Module":{"Main":true}}`,
		// Nil module: skipped.
		`{"Dir":"/no/mod","ImportPath":"m/nomod"}`,
		// Third-party versioned module (not main, no replace): skipped.
		`{"Dir":"/cache/yaml","ImportPath":"gopkg.in/yaml.v3","Module":{"Main":false}}`,
		// Versioned replace (Replace.Version != ""): skipped.
		`{"Dir":"/cache/rep","ImportPath":"example.com/vrep","Module":{"Main":false,"Replace":{"Version":"v1.2.3"}}}`,
		// Local filesystem replace (Replace.Version == ""): included.
		`{"Dir":"/local/rep","ImportPath":"example.com/lrep","Module":{"Main":false,"Replace":{"Version":""}}}`,
		// Main-module leaf with embed.
		`{"Dir":"/m/leaf","ImportPath":"m/leaf","Module":{"Main":true},"EmbedFiles":["a.txt"]}`,
		// Main-module helper with no prod deps, no embeds, and a single-dep test variant
		// carrying EmbedFiles so skipping ForTest entries is observable.
		`{"Dir":"/m/helper","ImportPath":"m/helper","Module":{"Main":true}}`,
		`{"Dir":"/m/helper","ImportPath":"m/helper [m/helper.test]","ForTest":"m/helper","Module":{"Main":true},"Deps":["m/leaf"],"EmbedFiles":["testonly.txt"]}`,
		// Main-module target importing leaf (duplicated with test-variant suffix)
		// BEFORE /local/rep so unsorted output fails slices.Equal and continue→break
		// on the dup skips /local/rep.
		`{"Dir":"/m/target","ImportPath":"m/target","Module":{"Main":true},"Deps":["fmt","m/nodir","gopkg.in/yaml.v3","example.com/vrep","m/leaf","m/leaf [m/target.test]","example.com/lrep","m/target"]}`,
		// Synthetic .test binary: skipped so helper never leaks into ProdDeps.
		`{"Dir":"/m/target","ImportPath":"m/target.test","Module":{"Main":true},"Deps":["m/helper","m/leaf"]}`,
		// Test variant for target adding helper and a cycle back to target.
		`{"Dir":"/m/target","ImportPath":"m/target_test [m/target.test]","ForTest":"m/target","Module":{"Main":true},"Deps":["m/helper","m/target [m/target.test]","m/leaf"]}`,
		// Test variant with no local deps: leaves TestDeps empty for leaf.
		`{"Dir":"/m/leaf","ImportPath":"m/leaf [m/leaf.test]","ForTest":"m/leaf","Module":{"Main":true},"Deps":["fmt"]}`,
	}, "\n")

	got, err := decodeTestDeps(strings.NewReader(stream))
	if err != nil {
		t.Fatalf("decodeTestDeps: %v", err)
	}

	wantProd := []string{"/local/rep", "/m/leaf"}
	if !slices.Equal(got.ProdDeps["/m/target"], wantProd) {
		t.Errorf("ProdDeps[target] = %v, want %v", got.ProdDeps["/m/target"], wantProd)
	}
	if _, exists := got.ProdDeps["/m/leaf"]; exists {
		t.Errorf("ProdDeps[leaf] should be omitted when empty, got %v", got.ProdDeps["/m/leaf"])
	}

	wantTest := []string{"/local/rep", "/m/helper", "/m/leaf"}
	if !slices.Equal(got.TestDeps["/m/target"], wantTest) {
		t.Errorf("TestDeps[target] = %v, want %v", got.TestDeps["/m/target"], wantTest)
	}
	if !slices.Equal(got.TestDeps["/m/helper"], []string{"/m/leaf"}) {
		t.Errorf("TestDeps[helper] = %v, want [/m/leaf]", got.TestDeps["/m/helper"])
	}
	if _, exists := got.TestDeps[""]; exists {
		t.Errorf("TestDeps[\"\"] must not be populated for unknown ForTest, got %v", got.TestDeps[""])
	}
	if _, exists := got.TestDeps["/m/leaf"]; exists {
		t.Errorf("TestDeps[leaf] should be omitted when empty, got %v", got.TestDeps["/m/leaf"])
	}

	if !slices.Equal(got.EmbedFiles["/m/leaf"], []string{"a.txt"}) {
		t.Errorf("EmbedFiles[leaf] = %v, want [a.txt]", got.EmbedFiles["/m/leaf"])
	}
	if _, exists := got.EmbedFiles["/m/helper"]; exists {
		t.Errorf("EmbedFiles[helper] should be omitted when empty")
	}
}
