package css

import "testing"

// gap decorations: list longhands, rule-* shorthands, insets; specified
// and computed serialization; column-rule lists keep the first value in
// the fields layout paints.
func TestGapDecorations(t *testing.T) {
	spec := []struct{ prop, in, want string }{
		{"column-rule-width", "repeat(auto, 10px, 20px), 30px", "repeat(auto, 10px, 20px), 30px"},
		{"row-rule-style", "dotted, dashed", "dotted, dashed"},
		{"rule", "repeat(auto, blue 6px, 5px solid red)", "repeat(auto, 6px blue, 5px solid red)"},
		{"column-rule", "currentcolor hidden medium", "hidden"},
		{"column-rule", "currentcolor none medium", "medium"},
		{"rule-inset", "10px / 20px", "10px 10px / 20px 20px"},
		{"rule-inset", "overlap-join overlap-join / overlap-join overlap-join", "overlap-join"},
		{"column-rule-inset-cap-start", "0", "0px"},
		{"rule-inset-cap", "10px 20px", "10px 20px"},
		{"rule-break", "intersection", "intersection"},
		{"rule-overlap", "column-over-row", "column-over-row"},
	}
	for _, c := range spec {
		b := ParseDeclarationBlock(c.prop + ": " + c.in)
		if got := b.GetPropertyValue(c.prop); got != c.want {
			t.Errorf("%s: %s: specified %q, want %q", c.prop, c.in, got, c.want)
		}
	}
	for _, c := range []struct{ prop, in string }{
		{"column-rule-width", "repeat(auto, 10px), thin, repeat(auto, thick)"}, {"row-rule-width", "30%"},
		{"rule-style", "repeat(0, solid)"}, {"rule", "red 5px solid red"}, {"rule-inset", "10px 20px 30px"},
		{"rule-break", "auto"}, {"row-rule-color", "repeat(auto, )"},
	} {
		if got := ParseDeclarationBlock(c.prop + ": " + c.in).GetPropertyValue(c.prop); got != "" {
			t.Errorf("%s: %s accepted as %q", c.prop, c.in, got)
		}
	}

	root := E("div", "id=d")
	cs := styleOf(t, `#d { color: lime; font-size: 40px; column-rule: repeat(4, 2px dotted red), 6px solid;
		row-rule-width: repeat(5, 10px, calc(10px + 0.5em)); rule-inset: 0.5em 30% / overlap-join; rule-visibility-items: around }`, root, "d")
	for prop, want := range map[string]string{
		"column-rule-width":                "repeat(4, 2px), 6px",
		"column-rule-color":                "repeat(4, rgb(255, 0, 0)), rgb(0, 255, 0)",
		"column-rule":                      "repeat(4, 2px dotted rgb(255, 0, 0)), 6px solid rgb(0, 255, 0)",
		"row-rule-width":                   "repeat(5, 10px, 30px)",
		"row-rule-color":                   "rgb(0, 255, 0)",
		"row-rule-style":                   "none",
		"row-rule-inset-cap-end":           "30%",
		"column-rule-inset-junction-start": "overlap-join",
		"rule-inset":                       "20px 30% / overlap-join overlap-join",
		"rule-visibility-items":            "around",
		"rule-break":                       "normal",
	} {
		if got := cs.GetPropertyValue(prop); got != want {
			t.Errorf("computed %s = %q, want %q", prop, got, want)
		}
	}
	if cs.ColumnRuleWidth != 2 || cs.ColumnRuleStyle != BorderStyleDotted || cs.ColumnRuleColor != RGB(255, 0, 0) {
		t.Errorf("column-rule fields = %v %v %v, want the first list value", cs.ColumnRuleWidth, cs.ColumnRuleStyle, cs.ColumnRuleColor)
	}
	cs = styleOf(t, "#d { column-rule: repeat(2, 4px solid red); column-rule-width: 7px }", root, "d")
	if got := cs.GetPropertyValue("column-rule-width"); got != "7px" || cs.ColumnRuleWidth != 7 {
		t.Errorf("single value after a list: %q %v", got, cs.ColumnRuleWidth)
	}
	if got := cs.GetPropertyValue("column-rule-style"); got != "repeat(2, solid)" {
		t.Errorf("column-rule-style = %q", got)
	}
}
