package engine

import (
	"testing"

	"browser/platform"
)

const tiCEPage = `<!DOCTYPE html><meta charset=utf-8><body style="margin:0">
<div id=ce contenteditable style="font-size:20px">
  <p>hello world</p>
  <p>sec<b>ond</b><br>line</p>
</div>
<script>
document.getElementById('ce').addEventListener('input', function(e){ console.log('input:' + e.inputType); });
</script>`

// TestTextInputContentEditable: an editing host is described with its
// text, selection and composition, and the keyboard's setSelection and
// setComposingRegion map back to the document.
func TestTextInputContentEditable(t *testing.T) {
	s := newServer(t, map[string]string{"/p": tiCEPage})
	rec := &tiRecorder{}
	tp := newWebPage(t, rec.config)
	tp.load(s.URL + "/p")
	const want = "hello world\nsecond\nline"

	tp.click("ce")
	rep := rec.wait(t, "ce text", func(r TextInputReport) bool { return r.Focused && r.HasText && r.State.Text == want })
	if st := rep.State; st.TextStart != 0 || !st.Multiline || st.CompStart != -1 {
		t.Errorf("ce: %+v", st)
	}

	// setSelection maps to the DOM selection
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: 6, End: 11})
	rec.wait(t, "select", func(r TextInputReport) bool { return r.State.SelStart == 6 && r.State.SelEnd == 11 })
	var sel string
	tp.do(func(d *Doc) { sel = d.ds.doc.Selection().String() })
	if sel != "world" {
		t.Errorf("selection %q, want world", sel)
	}
	// across the block break and the <b>
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: 15, End: 15})
	rec.wait(t, "caret in ond", func(r TextInputReport) bool { return r.State.SelStart == 15 && r.State.SelEnd == 15 })

	// a composition is spliced into the reported text at the caret
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: 11, End: 11})
	rec.wait(t, "caret after world", func(r TextInputReport) bool { return r.State.SelStart == 11 })
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionStart})
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "s", Cursor: 1})
	rep = rec.wait(t, "composing", func(r TextInputReport) bool { return r.State.CompStart == 11 })
	if st := rep.State; st.Text != "hello worlds\nsecond\nline" || st.CompEnd != 12 || st.SelStart != 12 {
		t.Errorf("composing: %+v", st)
	}
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionEnd})
	tp.SendInput(platform.KeyEvent{Key: "s", Text: "s", Down: true})
	tp.SendInput(platform.KeyEvent{Key: "s", Down: false})
	rec.wait(t, "commit", func(r TextInputReport) bool {
		return r.State.CompStart < 0 && r.State.Text == "hello worlds\nsecond\nline"
	})

	// setComposingRegion over "worlds": the caret stays, the region is
	// the composition; committing its own text changes nothing
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditComposeRegion, Start: 6, End: 12})
	rep = rec.wait(t, "region", func(r TextInputReport) bool { return r.State.CompStart == 6 && r.State.CompEnd == 12 })
	if st := rep.State; st.SelStart != 12 || st.Text != "hello worlds\nsecond\nline" {
		t.Errorf("region: %+v", st)
	}
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionEnd})
	tp.SendInput(platform.KeyEvent{Key: "worlds", Text: "worlds", Down: true})
	tp.SendInput(platform.KeyEvent{Key: "worlds", Down: false})
	rec.wait(t, "region kept", func(r TextInputReport) bool {
		return r.State.CompStart < 0 && r.State.Text == "hello worlds\nsecond\nline"
	})

	// a region whose composition shows other text is replaced by it
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditComposeRegion, Start: 6, End: 12})
	rec.wait(t, "region 2", func(r TextInputReport) bool { return r.State.CompStart == 6 })
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "word", Cursor: 4})
	rep = rec.wait(t, "replaced", func(r TextInputReport) bool { return r.State.Text == "hello word\nsecond\nline" })
	if st := rep.State; st.CompStart != 6 || st.CompEnd != 10 || st.SelStart != 10 {
		t.Errorf("replacing: %+v", st)
	}
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionEnd})
	tp.SendInput(platform.KeyEvent{Key: "word", Text: "word", Down: true})
	tp.SendInput(platform.KeyEvent{Key: "word", Down: false})
	rec.wait(t, "committed", func(r TextInputReport) bool {
		return r.State.CompStart < 0 && r.State.Text == "hello word\nsecond\nline"
	})
	var txt string
	tp.do(func(d *Doc) { txt = d.ds.doc.GetElementByID("ce").TextContent() })
	if want := "\n  hello word\n  second" + "line\n"; txt != want {
		t.Errorf("document text %q, want %q", txt, want)
	}
	if !tp.hasLog("input:deleteCompositionText") || !tp.hasLog("input:insertCompositionText") {
		t.Errorf("missing input events")
	}
}

// TestTextInputCEModelBounds: a hostile editing host is walked within
// the bounds and positions still map.
func TestTextInputCEModelBounds(t *testing.T) {
	deep := ""
	for i := 0; i < 400; i++ {
		deep += "<span>"
	}
	deep += "x"
	page := `<!DOCTYPE html><div id=ce contenteditable>` + deep + `</div>`
	s := newServer(t, map[string]string{"/p": page})
	rec := &tiRecorder{}
	tp := newWebPage(t, rec.config)
	tp.load(s.URL + "/p")
	tp.click("ce")
	rec.wait(t, "ce", func(r TextInputReport) bool { return r.Focused })
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: 0, End: 99})
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditComposeRegion, Start: 5, End: 1})
	tp.idle()
}
