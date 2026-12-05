package coverage

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// Block represents a single coverage block from a Go coverage profile.
type Block struct {
	File      string
	StartLine int
	StartCol  int
	EndLine   int
	EndCol    int
	Count     int
}

// Profile holds parsed coverage data indexed by file path for O(blocks-in-file) lookup.
type Profile struct {
	byFile map[string][]Block
}

// ParseFile parses a Go coverage profile file.
// Format: mode line, then "file:startLine.startCol,endLine.endCol numStmt count"
func ParseFile(path string) (*Profile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("opening coverage profile: %w", err)
	}
	defer func() { _ = f.Close() }()
	return parseReader(f)
}

// ParseBytes parses a Go coverage profile already in memory.
func ParseBytes(data []byte) (*Profile, error) {
	return parseReader(bytes.NewReader(data))
}

func parseReader(r io.Reader) (*Profile, error) {
	byFile := make(map[string][]Block)
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "mode:") {
			continue
		}
		b, err := parseLine(line)
		if err != nil {
			continue // Skip malformed lines.
		}
		byFile[b.File] = append(byFile[b.File], b)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading coverage profile: %w", err)
	}

	return &Profile{byFile: byFile}, nil
}

// allBlocks returns every parsed block across all files in the profile.
func (p *Profile) allBlocks() []Block {
	var blocks []Block
	for _, fb := range p.byFile {
		blocks = append(blocks, fb...)
	}
	return blocks
}

// CoversPosition reports whether (file, line, col) is considered covered:
// true if it falls within any block with Count > 0, or if it falls outside
// every block in a file that has at least one Count > 0 block (so uninstrumented
// positions in tested files are still tested while Count == 0 gaps stay uncovered).
func (p *Profile) CoversPosition(file string, line, col int) bool {
	hasCovered := false
	inAny := false
	for _, b := range p.byFile[file] {
		if b.Count > 0 {
			hasCovered = true
		}
		if inBlock(b, line, col) {
			if b.Count > 0 {
				return true
			}
			inAny = true
		}
	}
	return hasCovered && !inAny
}

// IsCovered returns true if the given position (file, line, col) falls
// within a coverage block with count > 0.
func (p *Profile) IsCovered(file string, line, col int) bool {
	for _, b := range p.byFile[file] {
		if b.Count > 0 && inBlock(b, line, col) {
			return true
		}
	}
	return false
}

// HasCoveredBlock reports whether the file has at least one block with count > 0.
func (p *Profile) HasCoveredBlock(file string) bool {
	for _, b := range p.byFile[file] {
		if b.Count > 0 {
			return true
		}
	}
	return false
}

// IsInAnyBlock reports whether the position falls within any block (covered or not).
func (p *Profile) IsInAnyBlock(file string, line, col int) bool {
	for _, b := range p.byFile[file] {
		if inBlock(b, line, col) {
			return true
		}
	}
	return false
}

func inBlock(b Block, line, col int) bool {
	// Check if (line, col) is within [startLine.startCol, endLine.endCol].
	if line < b.StartLine || line > b.EndLine {
		return false
	}
	if line == b.StartLine && col < b.StartCol {
		return false
	}
	if line == b.EndLine && col > b.EndCol {
		return false
	}
	return true
}

// parseLine parses a single coverage profile line.
// Format: "file:startLine.startCol,endLine.endCol numStmt count"
func parseLine(line string) (Block, error) {
	// Split "file:rest" at the last colon (file paths on Windows have colons).
	lastColon := strings.LastIndex(line, ":")
	if lastColon < 0 {
		return Block{}, fmt.Errorf("no colon in line")
	}
	file := line[:lastColon]
	rest := line[lastColon+1:]

	// rest = "startLine.startCol,endLine.endCol numStmt count"
	parts := strings.Fields(rest)
	if len(parts) != 3 {
		return Block{}, fmt.Errorf("expected 3 fields, got %d", len(parts))
	}

	rangeStr := parts[0] // "startLine.startCol,endLine.endCol"
	if _, err := strconv.Atoi(parts[1]); err != nil {
		return Block{}, err
	}
	count, err := strconv.Atoi(parts[2])
	if err != nil {
		return Block{}, err
	}

	// Parse "startLine.startCol,endLine.endCol"
	comma := strings.Index(rangeStr, ",")
	if comma < 0 {
		return Block{}, fmt.Errorf("no comma in range")
	}
	startStr := rangeStr[:comma]
	endStr := rangeStr[comma+1:]

	startLine, startCol, err := parseLineCol(startStr)
	if err != nil {
		return Block{}, err
	}
	endLine, endCol, err := parseLineCol(endStr)
	if err != nil {
		return Block{}, err
	}

	return Block{
		File:      file,
		StartLine: startLine,
		StartCol:  startCol,
		EndLine:   endLine,
		EndCol:    endCol,
		Count:     count,
	}, nil
}

func parseLineCol(s string) (int, int, error) {
	dot := strings.Index(s, ".")
	if dot < 0 {
		return 0, 0, fmt.Errorf("no dot in %q", s)
	}
	line, err := strconv.Atoi(s[:dot])
	if err != nil {
		return 0, 0, err
	}
	col, err := strconv.Atoi(s[dot+1:])
	if err != nil {
		return 0, 0, err
	}
	return line, col, nil
}
