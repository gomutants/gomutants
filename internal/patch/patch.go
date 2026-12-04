package patch

import (
	"encoding/json"
	"fmt"
	"os"
)

// Apply returns a copy of original with bytes [start:end) replaced by replacement.
func Apply(original []byte, start, end int, replacement string) ([]byte, error) {
	if start < 0 || end > len(original) || start > end {
		return nil, fmt.Errorf("patch: invalid range [%d:%d) in %d-byte file", start, end, len(original))
	}
	// Pre-size so the three appends below don't grow the backing array.
	// For large files × many mutants this saves ~2× the final size in churn.
	out := make([]byte, 0, len(original)-(end-start)+len(replacement))
	out = append(out, original[:start]...)
	out = append(out, replacement...)
	out = append(out, original[end:]...)
	return out, nil
}

// WriteOverlay writes patched Go source to srcPath and a `go -overlay` JSON
// file at overlayPath mapping origFile to srcPath.
func WriteOverlay(srcPath, overlayPath, origFile string, content []byte) error {
	// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="temp file mode bits are observably irrelevant; read back by go -overlay in the same process"
	if err := os.WriteFile(srcPath, content, 0o644); err != nil {
		return err
	}
	b, _ := json.Marshal(struct {
		Replace map[string]string `json:"Replace"`
	}{
		Replace: map[string]string{origFile: srcPath},
	})
	// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="temp file mode bits are observably irrelevant; read back by go -overlay in the same process"
	return os.WriteFile(overlayPath, b, 0o644)
}
