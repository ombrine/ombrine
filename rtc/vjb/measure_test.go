package vjb

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
)

// TestMeasureProfiles runs 30 fps video with NACK/RTX and key frame
// requests over the vnet impairment profiles and reports the receive
// buffer delay (design b.5: 10-40 ms), capture-to-render time, delivered
// frames, freezes and feedback. RX_MEASURE=<file> also writes the table.
func TestMeasureProfiles(t *testing.T) {
	ms := time.Millisecond
	profiles := []struct {
		name string
		link vnet.LinkConfig
	}{
		{"clean 25 ms", vnet.LinkConfig{Delay: 25 * ms}},
		{"jitter 10 ms", vnet.LinkConfig{Delay: 25 * ms, Jitter: 10 * ms}},
		{"jitter 30 ms", vnet.LinkConfig{Delay: 25 * ms, Jitter: 30 * ms}},
		{"loss 2 %", vnet.LinkConfig{Delay: 25 * ms, Loss: 0.02}},
		{"loss 5 %", vnet.LinkConfig{Delay: 25 * ms, Loss: 0.05}},
		{"loss 10 %", vnet.LinkConfig{Delay: 25 * ms, Loss: 0.10}},
		{"jitter 10 + loss 2 %", vnet.LinkConfig{Delay: 25 * ms, Jitter: 10 * ms, Loss: 0.02}},
		{"reorder 5 % + dup 5 %", vnet.LinkConfig{Delay: 25 * ms, Reorder: 0.05, Duplicate: 0.05}},
		{"1 Mb/s cap", vnet.LinkConfig{Delay: 25 * ms, BandwidthBps: 1_000_000, QueueBytes: 32 << 10}},
	}
	var b strings.Builder
	b.WriteString("| profile | frames delivered | buffer delay | capture->render (median) | freezes (total) | NACKed seqs | PLIs | lost after repair |\n|---|---|---|---|---|---|---|---|\n")
	for i, p := range profiles {
		c := newCallSim(p.link, uint64(200+i), Config{})
		c.rx.SetRTT(2*p.link.Delay + 5*ms)
		c.run(30 * time.Second)
		st := c.rx.Stats()
		gd := append([]time.Duration(nil), c.glassDelay...)
		med := time.Duration(0)
		if len(gd) > 0 {
			for a := 1; a < len(gd); a++ {
				for k := a; k > 0 && gd[k] < gd[k-1]; k-- {
					gd[k], gd[k-1] = gd[k-1], gd[k]
				}
			}
			med = gd[len(gd)/2]
		}
		fmt.Fprintf(&b, "| %s | %d/%d | %v | %v | %d (%v) | %d | %d | %d |\n", p.name, len(c.delivered), c.snd.frame,
			st.CurrentDelay, med.Round(100*time.Microsecond), st.FreezeCount, st.TotalFreezesDuration, st.NackedPackets, len(c.plis), st.PacketsLost)
	}
	t.Log("\n" + b.String())
	if f := os.Getenv("RX_MEASURE"); f != "" {
		os.WriteFile(f, []byte(b.String()), 0o644)
	}
}
