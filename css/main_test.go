package css

import (
	"fmt"
	"os"
	"testing"
)

// TestMain fails the package's tests when any of them wrote through the
// shared initial style's groups (CheckInitialStyle).
func TestMain(m *testing.M) {
	code := m.Run()
	if err := CheckInitialStyle(); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL:", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}
