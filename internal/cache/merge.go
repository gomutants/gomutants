package cache

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"

	"github.com/gomutants/gomutants/internal/mutator"
)

// MergeFiles reads and merges multiple incremental cache files (for example,
// per-shard caches produced by parallel CI jobs) into one unified Cache.
func MergeFiles(paths []string) (*Cache, error) {
	caches := make([]*Cache, 0, len(paths))
	for _, p := range paths {
		c, err := readCacheFile(p)
		if err != nil {
			return nil, err
		}
		caches = append(caches, c)
	}
	return Merge(caches)
}

func readCacheFile(path string) (*Cache, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading cache %s: %w", path, err)
	}
	var c Cache
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("parsing cache %s: %w", path, err)
	}
	return &c, nil
}

// Merge combines multiple compatible Cache instances into one. All inputs must
// match SchemaVersion and every metadata gate field (GoModule, ToolVersion,
// BuildTags, TestFlags, GoToolchain). CoverageProfile is preserved only when
// every input shares the same non-empty CoverageKey.
func Merge(caches []*Cache) (*Cache, error) {
	if len(caches) == 0 {
		return nil, fmt.Errorf("no caches provided to merge")
	}
	base := caches[0]
	if err := validateCacheCompatibility(base, caches); err != nil {
		return nil, err
	}

	byKey := make(map[entryKey]Entry)
	for _, c := range caches {
		for _, e := range c.Entries {
			if prev, exists := byKey[e.entryKey]; exists {
				byKey[e.entryKey] = pickEntry(prev, e)
				continue
			}
			byKey[e.entryKey] = e
		}
	}

	entries := make([]Entry, 0, len(byKey))
	for _, e := range byKey {
		entries = append(entries, e)
	}
	slices.SortFunc(entries, compareEntry)

	out := &Cache{
		SchemaVersion: base.SchemaVersion,
		GoModule:      base.GoModule,
		ToolVersion:   base.ToolVersion,
		BuildTags:     base.BuildTags,
		TestFlags:     base.TestFlags,
		GoToolchain:   base.GoToolchain,
		Entries:       entries,
	}
	if sharedCoverage(caches) {
		out.CoverageKey = base.CoverageKey
		out.CoverageProfile = base.CoverageProfile
	}
	return out, nil
}

func validateCacheCompatibility(base *Cache, caches []*Cache) error {
	for i, c := range caches {
		if c.SchemaVersion != SchemaVersion {
			return fmt.Errorf("cache #%d has unsupported schema_version %d (supported: %d)", i+1, c.SchemaVersion, SchemaVersion)
		}
		if err := compareCacheMeta(base, c, i+1); err != nil {
			return err
		}
	}
	return nil
}

func compareCacheMeta(base, other *Cache, idx int) error {
	switch {
	case other.GoModule != base.GoModule:
		return fmt.Errorf("cache #%d go_module mismatch: %q vs %q", idx, base.GoModule, other.GoModule)
	case other.ToolVersion != base.ToolVersion:
		return fmt.Errorf("cache #%d tool_version mismatch: %q vs %q", idx, base.ToolVersion, other.ToolVersion)
	case other.BuildTags != base.BuildTags:
		return fmt.Errorf("cache #%d build_tags mismatch: %q vs %q", idx, base.BuildTags, other.BuildTags)
	case other.TestFlags != base.TestFlags:
		return fmt.Errorf("cache #%d test_flags mismatch: %q vs %q", idx, base.TestFlags, other.TestFlags)
	case other.GoToolchain != base.GoToolchain:
		return fmt.Errorf("cache #%d go_toolchain mismatch: %q vs %q", idx, base.GoToolchain, other.GoToolchain)
	default:
		return nil
	}
}

func pickEntry(prev, next Entry) Entry {
	if prev.PkgHash == next.PkgHash && prev.TestsHash == next.TestsHash {
		if next.Status == mutator.StatusEquivalent.String() && prev.Status == mutator.StatusLived.String() {
			return next
		}
		return prev
	}
	return next
}

func sharedCoverage(caches []*Cache) bool {
	key := caches[0].CoverageKey
	if key == "" {
		return false
	}
	for _, c := range caches {
		if c.CoverageKey != key || c.CoverageProfile == "" {
			return false
		}
	}
	return true
}
