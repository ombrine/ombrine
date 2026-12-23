package layout

import "testing"

// Overflowing space-around/space-evenly fall back to safe center (start),
// not center (testdata/oracle flex/gap-overflow-space-around-evenly); an
// item whose height is an unresolvable percentage is not stretched
// (flex/pct-height-stretched-indefinite-row).
func TestFlexSpaceFallbackAndPercentNoStretch(t *testing.T) {
	p := layoutHTML(t, reset+`<style>
.r{display:flex;width:120px;height:20px;gap:20px}
.r div{flex:none;width:80px;height:20px}
#f{display:flex;width:300px}
#a{width:80px;height:120px}
#c{width:80px;height:50%}
#c-in{height:50%;width:40px}
</style>
<div class=r style="justify-content:space-around"><div id=sa1></div><div id=sa2></div></div>
<div class=r style="justify-content:space-evenly"><div id=se1></div><div id=se2></div></div>
<div id=f><div id=a></div><div id=c><div id=c-in></div></div></div>`, 800, 600)
	p.expect("sa1", 0, 0, 80, 20)
	p.expect("sa2", 100, 0, 80, 20)
	p.expect("se1", 0, 20, 80, 20)
	p.expect("se2", 100, 20, 80, 20)
	p.expect("c", 80, 40, 80, 0)
	p.expect("c-in", 80, 40, 40, 0)
}
