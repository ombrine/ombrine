package gctune

import (
	"runtime/debug"
	"testing"

	"browser/internal/iosenv"
)

func TestIOSLimitsAndBudgetScale(t *testing.T) {
	const G, M = int64(1) << 30, int64(1) << 20

	// Never falls back to host physical RAM: 0 uses conservative 512 MB default.
	soft, hard := iosLimitPair(0)
	if hard != 512*M || soft != 384*M {
		t.Errorf("iosLimitPair(0) = (%dM, %dM), want (384M, 512M)", soft>>20, hard>>20)
	}
	// Clamped floor & ceiling.
	soft, hard = iosLimitPair(16 * M)
	if hard != iosMinLimit || soft != iosMinLimit*3/4 {
		t.Errorf("iosLimitPair(16M) = (%dM, %dM)", soft>>20, hard>>20)
	}
	soft, hard = iosLimitPair(16 * G)
	if hard != iosMaxLimit || soft != iosMaxLimit*3/4 {
		t.Errorf("iosLimitPair(16G) = (%dM, %dM)", soft>>20, hard>>20)
	}
	// Typical 4 GB / 6 GB / 8 GB iPhone available-memory values.
	soft, hard = iosLimitPair(1 * G)
	if hard != 1*G || soft != 768*M {
		t.Errorf("iosLimitPair(1G) = (%dM, %dM), want (768M, 1024M)", soft>>20, hard>>20)
	}

	// BudgetScale under iOS follows memLimitBytes, never returns 1.
	defer iosenv.SetActiveForTest(true)()
	iosenv.Configure("", "", "", 0, 0)
	if got := BudgetScale(); got != 1.0/8 {
		t.Errorf("BudgetScale(0) = %v, want 1/8", got)
	}
	iosenv.SetMemLimitBytes(1 * G)
	if got := BudgetScale(); got != 1.0/8 {
		t.Errorf("BudgetScale(1G) = %v, want 1/8", got)
	}
	iosenv.SetMemLimitBytes(1500 * M)
	if got := BudgetScale(); got != 1.0/6 {
		t.Errorf("BudgetScale(1.5G) = %v, want 1/6", got)
	}
	iosenv.SetMemLimitBytes(2500 * M)
	if got := BudgetScale(); got != 1.0/4 {
		t.Errorf("BudgetScale(2.5G) = %v, want 1/4", got)
	}
}

func TestIOSSetMemLimit(t *testing.T) {
	t.Setenv("GOMEMLIMIT", "")
	defer iosenv.SetActiveForTest(true)()

	// Preserve runtime limit and gctune limit state across the test.
	prevRT := debug.SetMemoryLimit(-1)
	mu.Lock()
	prevOurs, prevSoft, prevRatio, prevMax, prevCur := limitOurs, softLimit, hardRatio, hardMax, curLimit
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		limitOurs, softLimit, hardRatio, hardMax, curLimit = prevOurs, prevSoft, prevRatio, prevMax, prevCur
		mu.Unlock()
		debug.SetMemoryLimit(prevRT)
	})

	const M = int64(1) << 20
	SetMemLimit(600 * M)
	if got := SoftLimit(); got != 450*M {
		t.Errorf("SoftLimit = %dM, want 450M", got>>20)
	}
	if got := HardLimit(); got != 600*M {
		t.Errorf("HardLimit = %dM, want 600M", got>>20)
	}
	if got := debug.SetMemoryLimit(-1); got != 450*M {
		t.Errorf("runtime GOMEMLIMIT = %dM, want 450M", got>>20)
	}
	// Updating downward shrinks limits immediately.
	SetMemLimit(320 * M)
	if got := SoftLimit(); got != 240*M {
		t.Errorf("updated SoftLimit = %dM, want 240M", got>>20)
	}
	if got := HardLimit(); got != 320*M {
		t.Errorf("updated HardLimit = %dM, want 320M", got>>20)
	}
}
