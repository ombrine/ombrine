package grid

import (
	"math"
	"testing"
)

func TestCentralSynthesizedBaseline(t *testing.T) {
	// In central baseline writing modes (vertical-rl / vertical-lr), an item
	// with no baseline synthesizes its baseline at h/2 (border-box center).
	c := container("display:grid; grid-template-columns:50px 50px; align-items:baseline", 100, -1)
	c.CentralBaseline = true
	empty := newItem("", 20, 20, 40) // NaN baseline -> synthesized to 20 (h/2)
	text := newItem("", 20, 20, 20)
	text.baseline = 10
	run(c, empty, text)
	// empty has central baseline 20, text has baseline 10 -> text shifts by +10.
	checkF(t, "empty.y", empty.y, 0)
	checkF(t, "text.y", text.y, 10)
}

func TestGridExtentReported(t *testing.T) {
	// ContainerResult.GridW / GridH report total track extent even when tracks
	// overflow ContentW / ContentH (used for scroll container overflow).
	c := container("display:grid; grid-template-columns:300px; grid-template-rows:250px", 100, 100)
	res := run(c)
	checkF(t, "GridW", res.GridW, 300)
	checkF(t, "GridH", res.GridH, 250)
	if math.IsNaN(res.GridW) || math.IsNaN(res.GridH) {
		t.Fatalf("unexpected NaN extent")
	}
}
