package gctune

import "testing"

func TestMobileLimit(t *testing.T) {
	const G, M = int64(1) << 30, int64(1) << 20
	for _, c := range []struct {
		total    int64
		memClass int
		low      bool
		want     int64
	}{
		{8 * G, 256, false, 2 * G},
		{4 * G, 192, false, 1 * G},
		{3 * G, 128, false, 768 * M},
		{2 * G, 128, true, 341 * M}, // a sixth, above 2 x memory class and 256 MB
		{1 * G, 96, true, 256 * M},
		{16 * G, 512, false, 3 * G},
		{0, 0, false, 512 * M},         // unknown: a 2 GB phone
		{400 * M, 512, false, 200 * M}, // never above half the memory
	} {
		got := mobileLimit(c.total, c.memClass, c.low)
		if d := got - c.want; d < -M || d > M {
			t.Errorf("mobileLimit(%d MB, %d, %v) = %d MB, want %d MB", c.total>>20, c.memClass, c.low, got>>20, c.want>>20)
		}
	}
}

func TestBudgetScale(t *testing.T) {
	const G = int64(1) << 30
	if s := budgetScale(8*G, false); s != 0.25 {
		t.Errorf("8 GB: %v", s)
	}
	if s := budgetScale(6*G-100<<20, false); s != 1.0/6 {
		t.Errorf("6 GB: %v", s)
	}
	if s := budgetScale(3*G-200<<20, false); s != 1.0/8 {
		t.Errorf("3 GB: %v", s)
	}
	if s := budgetScale(8*G, true); s != 1.0/8 {
		t.Errorf("low RAM: %v", s)
	}
	if BudgetScale() != 1 {
		t.Error("BudgetScale off Android")
	}
	c := mobileConfig(Config{Floor: 1 << 20}, 8*G)
	if c.Floor != 1<<20 || c.IdleSlack != 16<<20 || c.BoostMax != 256<<20 {
		t.Errorf("mobileConfig = %+v", c)
	}
}
