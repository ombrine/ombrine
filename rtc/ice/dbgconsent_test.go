package ice

import (
	"testing"
	"time"
)

// TestConsentQuietProbing: on an idle connection (no media) the receive
// time of the pair in use never gets close to the disconnect timeout,
// because consent checks speed up once the pair has been quiet for half of
// it.
func TestConsentQuietProbing(t *testing.T) {
	e := newEnv(t, 11)
	ha := e.host(nil, "a", "198.51.100.10", 5*time.Millisecond)
	hb := e.host(nil, "b", "198.51.100.20", 5*time.Millisecond)
	a := e.agent("a", ha, true, nil)
	b := e.agent("b", hb, false, nil)
	connect(a, b)
	if !e.run([]*peer{a, b}, 5*time.Second, bothConnected(a, b)) {
		t.Fatal("not connected")
	}
	worst := time.Duration(0)
	for i := 0; i < 240; i++ {
		e.run([]*peer{a, b}, 250*time.Millisecond, nil)
		for _, p := range []*peer{a, b} {
			if q := p.a.sendPair(); q != nil {
				worst = max(worst, e.clk.Now().Sub(q.lastRecv))
			}
		}
	}
	if worst >= disconnectTimeout-time.Second {
		t.Fatalf("receive gap reached %v", worst)
	}
	t.Logf("largest receive gap on an idle pair: %v", worst)
}
