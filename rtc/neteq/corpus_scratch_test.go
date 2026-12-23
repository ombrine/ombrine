package neteq

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestReplayFuzzCorpus replays a directory of FuzzNetEqInsert inputs
// (NETEQ_CORPUS, e.g. a lab host's fuzz cache) and reports slow ones;
// skipped when the variable is unset.
func TestReplayFuzzCorpus(t *testing.T) {
	dir := os.Getenv("NETEQ_CORPUS")
	if dir == "" {
		t.Skip("NETEQ_CORPUS not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		lines := strings.Split(string(b), "\n")
		if len(lines) < 2 {
			continue
		}
		data, err := strconv.Unquote(strings.TrimSuffix(strings.TrimPrefix(lines[1], "[]byte("), ")"))
		if err != nil {
			continue
		}
		st := time.Now()
		fuzzNetEq(t, []byte(data))
		if d := time.Since(st); d > 100*time.Millisecond {
			t.Logf("%s slow: %v", f, d)
		}
	}
}
