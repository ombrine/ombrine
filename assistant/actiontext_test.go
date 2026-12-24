package assistant

import (
	"strings"
	"testing"
)

func TestTextEnglish(t *testing.T) {
	lbl := target{name: "Place order", role: "button"}.label("e5")
	if got := txt("click", ts("target", lbl)).English(); got != "Click “Place order” (button)" {
		t.Errorf("click: %q", got)
	}
	if got := txt("type_into_enter", tn("n", 3), ts("target", target{unknown: true}.label("e2"))).English(); got != "Type 3 characters into element e2 and press Enter" {
		t.Errorf("type: %q", got)
	}
	l := []Text{txt("src_page"), txt("plain", tv("text", "a.example"))}
	if got := txt("flow_read_from", tl("sources", l)).English(); got != "content from web page content, a.example" {
		t.Errorf("list: %q", got)
	}
	if got := txt("no such key").English(); got != "" {
		t.Errorf("unknown key: %q", got)
	}
	for _, k := range TextKeys() {
		if strings.Count(TextTemplate(k), "{") != strings.Count(TextTemplate(k), "}") {
			t.Errorf("%s: unbalanced template", k)
		}
	}
}

// An action keeps its structured texts in step with its strings.
func TestActionTextsInStep(t *testing.T) {
	var a Action
	a.setTitle(txt("fill", tn("n", 2)))
	a.addLine(txt("line_post"))
	a.Lines = append(a.Lines, "raw")
	a.addLine(txt("val_on"))
	if a.Title != "Fill 2 form fields" || len(a.LineTexts) != 3 || a.LineTexts[1].Key != "" || a.Lines[2] != "on" {
		t.Errorf("%+v", a)
	}
}
