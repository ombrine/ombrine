package neteq

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
)

// TestMeasureProfiles runs the jitter buffer over the vnet impairment
// profiles and reports playout delay and concealment against the design's
// latency budget (b.5: jitter buffer 20-40 ms on a clean network; d.1:
// delay within 20 ms of the 95th-percentile jitter, concealment matching
// loss). RX_MEASURE=<file> also writes the table as markdown.
func TestMeasureProfiles(t *testing.T) {
	ms := time.Millisecond
	type prof struct {
		name string
		c    simConfig
	}
	profiles := []prof{
		{"clean 30 ms", simConfig{Link: vnet.LinkConfig{Delay: 30 * ms}}},
		{"jitter 10 ms", simConfig{Link: vnet.LinkConfig{Delay: 30 * ms, Jitter: 10 * ms}}},
		{"jitter 20 ms", simConfig{Link: vnet.LinkConfig{Delay: 30 * ms, Jitter: 20 * ms}}},
		{"jitter 50 ms", simConfig{Link: vnet.LinkConfig{Delay: 30 * ms, Jitter: 50 * ms}}},
		{"jitter 100 ms", simConfig{Link: vnet.LinkConfig{Delay: 30 * ms, Jitter: 100 * ms}}},
		{"loss 2 %", simConfig{Link: vnet.LinkConfig{Delay: 30 * ms, Loss: 0.02}}},
		{"loss 5 %", simConfig{Link: vnet.LinkConfig{Delay: 30 * ms, Loss: 0.05}}},
		{"loss 10 %", simConfig{Link: vnet.LinkConfig{Delay: 30 * ms, Loss: 0.10}}},
		{"burst loss", simConfig{Link: vnet.LinkConfig{Delay: 30 * ms}, Burst: true, BurstP: 0.02, BurstR: 0.3}},
		{"jitter 20 + loss 5 %", simConfig{Link: vnet.LinkConfig{Delay: 30 * ms, Jitter: 20 * ms, Loss: 0.05}}},
		{"reorder 10 % + dup 5 %", simConfig{Link: vnet.LinkConfig{Delay: 30 * ms, Reorder: 0.1, ReorderDelay: 15 * ms, Duplicate: 0.05}}},
		{"drift +100 ppm", simConfig{Link: vnet.LinkConfig{Delay: 30 * ms, Jitter: 5 * ms}, DriftPPM: 100}},
		{"drift -100 ppm", simConfig{Link: vnet.LinkConfig{Delay: 30 * ms, Jitter: 5 * ms}, DriftPPM: -100}},
	}
	var b strings.Builder
	b.WriteString("| profile | net jitter p95 | target | playout delay mean (max) | delay - p95 | jitterBufferDelay | loss | concealed | accel/pexp | clicks |\n|---|---|---|---|---|---|---|---|---|---|\n")
	for i, p := range profiles {
		p.c.Duration = 60 * time.Second
		p.c.Seed = uint64(100 + i)
		r := simulate(p.c)
		fmt.Fprintf(&b, "| %s | %v | %v | %v (%v) | %v | %v | %.2f %% | %.2f %% | %d/%d | %d |\n",
			p.name, r.JitterP95.Round(100*time.Microsecond), r.Stats.TargetDelay, r.MeanDelay.Round(100*time.Microsecond), r.MaxDelay.Round(100*time.Microsecond),
			(r.MeanDelay - r.JitterP95).Round(100*time.Microsecond), r.MeanJBDelay.Round(100*time.Microsecond),
			100*r.LossRatio, 100*r.ConcealRatio, r.Stats.Accelerates, r.Stats.PreemptiveExpands, r.Clicks)
	}
	t.Log("\n" + b.String())
	if f := os.Getenv("RX_MEASURE"); f != "" {
		os.WriteFile(f, []byte(b.String()), 0o644)
	}
}
