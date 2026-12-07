package owner

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestGenerateReportReturnsOutputError(t *testing.T) {
	r := newTestRepo(t)
	r.commit("Alice <alice@example.org>", "Add file", map[string]string{"a": "one\n"})

	output := filepath.Join(t.TempDir(), "missing", "report.html")
	err := GenerateReport(r.dir, "HEAD", output, Options{})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("GenerateReport() error = %v, want a missing output directory error", err)
	}
}
