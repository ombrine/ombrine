package css

import (
	"fmt"
	"testing"
)

// Equal rare groups of elements styled by the same rules are shared; a
// shorthand resetting rare longhands to their initial values keeps the
// shared initial group; writes through the setters (animations) and
// Clone copy the group first.
func TestRareGroupSharing(t *testing.T) {
	sheet := ParseStylesheet(`td { border: 1px solid #ddd; padding: 2px }
		.card { box-shadow: 0 2px 6px rgba(0,0,0,.2); transform: rotate(1deg) }
		.card.big { font-size: 30px; box-shadow: 0 1em 0 red }`, "", OriginAuthor)
	e := NewEngine(DefaultUAStylesheet())
	e.SetSheets([]*Stylesheet{sheet})
	var tds, cards []*tElem
	var rows []*tElem
	for i := 0; i < 4; i++ {
		row := E("tr", "", E("td", ""), E("td", ""))
		rows = append(rows, row)
		tds = append(tds, row.kids...)
		cards = append(cards, E("div", "class=card"))
	}
	E("table", "", rows...)
	big := E("div", "class=card.big")
	E("body", "", append(append([]*tElem(nil), cards...), big)...)
	for _, td := range tds {
		cs := e.Compute(td, nil, e.Compute(td.parent, nil, nil, PseudoNone), PseudoNone)
		if cs.RareResetStyle != initialRare {
			t.Fatalf("td owns a rare group (border shorthand reset border-image to initial)")
		}
	}
	var styles []*ComputedStyle
	for _, c := range cards {
		styles = append(styles, e.Compute(c, nil, nil, PseudoNone))
	}
	for i, cs := range styles {
		if cs.RareResetStyle != styles[0].RareResetStyle {
			t.Fatalf("card %d does not share the rare group", i)
		}
		if len(cs.BoxShadow) != 1 || cs.Transform == nil {
			t.Fatalf("card %d: box-shadow %v transform %v", i, cs.BoxShadow, cs.Transform)
		}
	}
	bs := e.Compute(big, nil, nil, PseudoNone)
	if bs.RareResetStyle == styles[0].RareResetStyle || bs.BoxShadow[0].OffsetY != 30 {
		t.Fatalf("big card: shared %v, shadow %+v", bs.RareResetStyle == styles[0].RareResetStyle, bs.BoxShadow)
	}
	before := fmt.Sprint(styles[1].BoxShadow, styles[1].Transform)
	// an animation frame: a clone sharing the group, written by a setter
	a := styles[0].CloneSharedRare()
	InterpolateProperty("box-shadow", styles[0], bs, a, 1)
	c := styles[2].Clone()
	c.Transform = nil
	if got := fmt.Sprint(styles[1].BoxShadow, styles[1].Transform); got != before {
		t.Fatalf("a write to a copy changed another card: %s, was %s", got, before)
	}
	if fmt.Sprint(a.BoxShadow) != fmt.Sprint(bs.BoxShadow) || c.Transform != nil {
		t.Fatalf("the copies were not written: %v %v", a.BoxShadow, c.Transform)
	}
}
