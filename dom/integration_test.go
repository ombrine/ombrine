package dom_test

import (
	"strings"
	"testing"
	"time"

	"browser/dom"
)

// Attribute and character data records are delivered after the change
// (DOM "change an attribute"), with the old value.
func TestMutationRecordAfterChange(t *testing.T) {
	doc := parse("<div id=d x=old>t</div>")
	d := doc.GetElementByID("d")
	var got []string
	doc.AddObserver(func(r dom.MutationRecord) {
		switch r.Type {
		case dom.MutationAttributes:
			v, ok := r.Target.GetAttribute(r.AttributeName)
			s := r.AttributeName + ":" + v
			if !ok {
				s += "(absent)"
			}
			if r.HasOldValue {
				s += " old=" + r.OldValue
			}
			got = append(got, s)
		case dom.MutationCharacterData:
			got = append(got, "data:"+r.Target.Data+" old="+r.OldValue)
		}
	})
	d.SetAttribute("x", "new")
	d.SetAttribute("y", "1")
	d.RemoveAttribute("x")
	d.FirstChild.SetData("u")
	want := []string{"x:new old=old", "y:1", "x:(absent) old=new", "data:u old=t"}
	if len(got) != len(want) {
		t.Fatalf("got %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("record %d: got %q want %q", i, got[i], want[i])
		}
	}
}

func TestBaseURLCache(t *testing.T) {
	doc := parse("<head></head><body><a id=a href=x>a</a></body>")
	doc.URL = "http://h/dir/page"
	if got := doc.BaseURL().String(); got != "http://h/dir/page" {
		t.Fatalf("base %s", got)
	}
	// mutations without <base> keep the cached value and are cheap
	body := doc.Body()
	start := time.Now()
	for i := 0; i < 5000; i++ {
		body.AppendChild(doc.CreateElement("span"))
		_ = doc.BaseURL()
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("BaseURL after mutations too slow: %v", el)
	}
	b := doc.CreateElement("base")
	b.SetAttribute("href", "http://other/sub/")
	doc.Head().AppendChild(b)
	if got := doc.BaseURL().String(); got != "http://other/sub/" {
		t.Errorf("after base insert: %s", got)
	}
	b.SetAttribute("href", "/root/")
	if got := doc.BaseURL().String(); got != "http://h/root/" {
		t.Errorf("after href change: %s", got)
	}
	doc.URL = "http://k/z"
	if got := doc.BaseURL().String(); got != "http://k/root/" {
		t.Errorf("after URL change: %s", got)
	}
	// a <base> nested in an inserted subtree
	b.Remove()
	if got := doc.BaseURL().String(); got != "http://k/z" {
		t.Errorf("after base removal: %s", got)
	}
	wrap := doc.CreateElement("div")
	b2 := doc.CreateElement("base")
	b2.SetAttribute("href", "http://deep/")
	wrap.AppendChild(b2)
	body.AppendChild(wrap)
	if got := doc.BaseURL().String(); got != "http://deep/" {
		t.Errorf("nested base: %s", got)
	}
}

func TestRangeSanitization(t *testing.T) {
	doc := parse(`<input id=a type=range min=10 max=20>
<input id=b type=range min=0 max=100 step=3 value=100>
<input id=c type=range min=5 max=1>
<input id=d type=range step=0.1 value=0.3>
<input id=e type=range min=0 max=10 step=any value=3.33>`)
	cases := map[string]string{"a": "15", "b": "99", "c": "5", "d": "0.3", "e": "3.33"}
	for id, want := range cases {
		if got := doc.GetElementByID(id).Value(); got != want {
			t.Errorf("#%s value %q want %q", id, got, want)
		}
	}
	a := doc.GetElementByID("a")
	a.SetValue("25")
	if a.Value() != "20" {
		t.Errorf("clamp high: %s", a.Value())
	}
	a.SetValue("3")
	if a.Value() != "10" {
		t.Errorf("clamp low: %s", a.Value())
	}
	a.SetValue("x")
	if a.Value() != "15" {
		t.Errorf("invalid: %s", a.Value())
	}
	a.SetValue("14.6")
	if a.Value() != "15" {
		t.Errorf("step rounding: %s", a.Value())
	}
	a.SetValue("12")
	a.SetAttribute("min", "13")
	if a.Value() != "13" {
		t.Errorf("min raised after set: %s", a.Value())
	}
}

func TestSelectednessSetting(t *testing.T) {
	doc := parse(`<select id=s><option disabled>a<option>b<option>c</select>
<select id=m size=3><option>a<option>b</select>
<select id=two><option selected>a<option selected>b</select>`)
	s := doc.GetElementByID("s")
	if s.SelectedIndex() != 1 {
		t.Errorf("first non-disabled: %d", s.SelectedIndex())
	}
	s.SetValue("nomatch")
	if s.SelectedIndex() != -1 {
		t.Errorf("after value=nomatch: %d", s.SelectedIndex())
	}
	// inserting an option re-runs the algorithm
	s.AppendChild(doc.CreateElement("option"))
	if s.SelectedIndex() != 1 {
		t.Errorf("after option insert: %d", s.SelectedIndex())
	}
	if m := doc.GetElementByID("m"); m.SelectedIndex() != -1 {
		t.Errorf("display size 3: %d", m.SelectedIndex())
	}
	two := doc.GetElementByID("two")
	if two.SelectedIndex() != 1 || two.Options()[0].Selected() {
		t.Errorf("two selected: idx=%d", two.SelectedIndex())
	}
	s.SetSelectedIndex(2)
	s.ResetFormControl()
	if s.SelectedIndex() != 1 {
		t.Errorf("after reset: %d", s.SelectedIndex())
	}
}

func TestActivationForMouseEventSubclasses(t *testing.T) {
	for _, iface := range []string{"MouseEvent", "PointerEvent", "Event"} {
		doc := parse(`<input id=c type=checkbox><a id=a href="/x">l</a>`)
		var activated []string
		doc.ActivationHook = func(n *dom.Node, ev *dom.Event) { activated = append(activated, n.LocalName) }
		c := doc.GetElementByID("c")
		ev := dom.NewEvent("click", true, true)
		ev.Interface = iface
		dom.Dispatch(c, ev, nil)
		ev2 := dom.NewEvent("click", true, true)
		ev2.Interface = iface
		dom.Dispatch(doc.GetElementByID("a"), ev2, nil)
		want := iface != "Event"
		if c.Checked() != want || (len(activated) == 1) != want {
			t.Errorf("%s: checked=%v activated=%v", iface, c.Checked(), activated)
		}
	}
}

// A click on a radio button that is already checked does not change its
// checkedness, so its activation fires no input/change.
func TestRadioActivationOnlyOnChange(t *testing.T) {
	doc := parse(`<input id=a type=radio name=g checked><input id=b type=radio name=g>`)
	a, b := doc.GetElementByID("a"), doc.GetElementByID("b")
	var got []string
	for _, n := range []*dom.Node{a, b} {
		for _, typ := range []string{"input", "change"} {
			n.AddEventListener(typ, &dom.Listener{Callback: typ + ":" + n.ID()})
		}
	}
	invoke := func(l *dom.Listener, ev *dom.Event) { got = append(got, l.Callback.(string)) }
	click := func(n *dom.Node) {
		ev := dom.NewEvent("click", true, true)
		ev.Interface = "MouseEvent"
		dom.Dispatch(n, ev, invoke)
	}
	click(a)
	click(b)
	click(b)
	if strings.Join(got, ",") != "input:b,change:b" || !b.Checked() || a.Checked() {
		t.Errorf("events %v, checked a=%v b=%v", got, a.Checked(), b.Checked())
	}
}
