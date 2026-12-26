package engine

import (
	"strings"
	"sync"
	"testing"
	"time"

	"browser/platform"
)

type tiRecorder struct {
	mu   sync.Mutex
	reps []TextInputReport
}

func (r *tiRecorder) config(c *Config) {
	c.OnTextInputState = func(rep TextInputReport) { r.mu.Lock(); r.reps = append(r.reps, rep); r.mu.Unlock() }
}

func (r *tiRecorder) last() TextInputReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.reps) == 0 {
		return TextInputReport{}
	}
	return r.reps[len(r.reps)-1]
}

func (r *tiRecorder) wait(t *testing.T, what string, cond func(TextInputReport) bool) TextInputReport {
	t.Helper()
	var rep TextInputReport
	waitUntil(t, what, func() bool { rep = r.last(); return cond(rep) })
	return rep
}

const tiPage = `<!DOCTYPE html><meta charset=utf-8><body style="margin:0">
<form>
<input id=a value="héllo wörld" style="font-size:20px;width:300px;display:block">
<select id=s><option>x</select>
<input id=b type=email style="display:block">
<input id=c type=number style="display:block">
<input id=d inputmode=numeric enterkeyhint=send style="display:block">
<input id=r readonly value=ro style="display:block">
<input id=p type=password value="s3cr€t" style="display:block">
<textarea id=t>line</textarea>
<button id=go>go</button>
</form>
<input id=lone type=search style="display:block">
<input id=solo style="display:block">
<div id=ce contenteditable style="height:20px">ce</div>
<button id=late>late</button>
<script>
var a = document.getElementById('a');
a.addEventListener('input', function(e){ console.log('input:' + e.inputType + ':' + a.value); });
document.getElementById('late').addEventListener('click', function(){
  var t0 = Date.now(); while (Date.now() - t0 < 1200) {}
  document.getElementById('solo').focus();
});
</script>`

func TestTextInputReport(t *testing.T) {
	s := newServer(t, map[string]string{"/p": tiPage})
	rec := &tiRecorder{}
	tp := newWebPage(t, rec.config)
	tp.load(s.URL + "/p")
	if rep := rec.last(); rep.Focused {
		t.Fatalf("focused before any focus: %+v", rep)
	}

	tp.click("a")
	rep := rec.wait(t, "a focused", func(r TextInputReport) bool { return r.Focused && r.HasText })
	st := rep.State
	if st.Kind != platform.TextInputText || st.Action != platform.ActionNext || st.Multiline {
		t.Errorf("a: kind %v action %v multiline %v (want text, next)", st.Kind, st.Action, st.Multiline)
	}
	if st.Text != "héllo wörld" || st.TextStart != 0 || st.SelStart != 11 || st.SelEnd != 11 || st.CompStart != -1 {
		t.Errorf("a: state %+v", st)
	}
	if st.Rect.Empty() {
		t.Errorf("a: no caret rect")
	}
	if !rep.Gesture {
		t.Errorf("a: a click's focus is not a gesture")
	}
	seqA := rep.FocusSeq

	// composition: in the value, reported as the composing region
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionStart})
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "ab", Cursor: 2})
	rep = rec.wait(t, "composition", func(r TextInputReport) bool { return r.State.CompStart >= 0 })
	if st := rep.State; st.Text != "héllo wörldab" || st.CompStart != 11 || st.CompEnd != 13 || st.SelStart != 13 {
		t.Errorf("composing: %+v", st)
	}
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionEnd})
	tp.SendInput(platform.KeyEvent{Key: "ab", Text: "ab", Down: true})
	tp.SendInput(platform.KeyEvent{Key: "ab", Down: false})
	rep = rec.wait(t, "commit", func(r TextInputReport) bool { return r.State.CompStart < 0 && r.State.Text == "héllo wörldab" })

	// setSelection
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: 1, End: 5})
	rep = rec.wait(t, "select", func(r TextInputReport) bool { return r.State.SelStart == 1 && r.State.SelEnd == 5 })

	// setComposingRegion over "wörld", then an update replaces it
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: 11, End: 11})
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditComposeRegion, Start: 6, End: 11})
	rep = rec.wait(t, "region", func(r TextInputReport) bool { return r.State.CompStart == 6 && r.State.CompEnd == 11 })
	if rep.State.SelStart != 11 {
		t.Errorf("the region moved the caret: %+v", rep.State)
	}
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "world", Cursor: 5})
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionEnd})
	tp.SendInput(platform.KeyEvent{Key: "world", Text: "world", Down: true})
	tp.SendInput(platform.KeyEvent{Key: "world", Down: false})
	tp.waitFor("region replaced", func(d *Doc) bool { return d.Document().GetElementByID("a").Value() == "héllo worldab" })

	// deleteSurroundingText around a caret, keeping it
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: 5, End: 5})
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditDelete, Before: 2, After: 1})
	tp.waitFor("deleted", func(d *Doc) bool { return d.Document().GetElementByID("a").Value() == "hélworldab" })
	rep = rec.wait(t, "caret after delete", func(r TextInputReport) bool { return r.State.Text == "hélworldab" })
	if rep.State.SelStart != 3 || rep.State.SelEnd != 3 {
		t.Errorf("caret after delete %+v", rep.State)
	}
	if !hasLog(tp, "input:deleteContentBackward:hélworldab") || !hasLog(tp, "input:deleteContentForward:hélloworldab") {
		t.Errorf("delete input events: %v", tp.logs.get("log "))
	}

	// Next skips the select: email field, then number, then numeric+send
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditFocusNext})
	rep = rec.wait(t, "next to b", func(r TextInputReport) bool { return r.FocusSeq != seqA && r.Focused })
	if st := rep.State; st.Kind != platform.TextInputEmail || st.Action != platform.ActionNext {
		t.Errorf("b: kind %v action %v", st.Kind, st.Action)
	}
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditFocusNext})
	rep = rec.wait(t, "next to c", func(r TextInputReport) bool { return r.State.Kind == platform.TextInputDecimal })
	if !rep.State.Signed {
		t.Error("c: type=number is not reported as signed")
	}
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditFocusNext})
	rep = rec.wait(t, "next to d", func(r TextInputReport) bool { return r.State.Kind == platform.TextInputNumber })
	if rep.State.Signed {
		t.Error("d: inputmode=numeric is reported as signed")
	}
	if rep.State.Action != platform.ActionSend {
		t.Errorf("d: action %v, want send (enterkeyhint)", rep.State.Action)
	}
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditFocusPrevious})
	rec.wait(t, "previous to c", func(r TextInputReport) bool { return r.State.Kind == platform.TextInputDecimal })

	// read-only: no keyboard
	tp.click("r")
	rec.wait(t, "readonly", func(r TextInputReport) bool { return r.Focused && r.State.Kind == platform.TextInputNone })

	// password: bullets, no learning
	tp.click("p")
	rep = rec.wait(t, "password", func(r TextInputReport) bool { return r.State.Kind == platform.TextInputPassword })
	if rep.State.Text != strings.Repeat("•", 6) || !rep.State.NoLearning || rep.State.SelStart != 6 {
		t.Errorf("password: %+v", rep.State)
	}

	// textarea: multi-line, Enter; the last field of the form
	tp.click("t")
	rep = rec.wait(t, "textarea", func(r TextInputReport) bool { return r.State.Multiline })
	if rep.State.Action != platform.ActionEnter || rep.State.Text != "line" {
		t.Errorf("textarea: %+v", rep.State)
	}

	// outside a form: search → Search, text → Go
	tp.click("lone")
	rep = rec.wait(t, "lone", func(r TextInputReport) bool { return r.State.Kind == platform.TextInputSearch })
	if rep.State.Action != platform.ActionSearch {
		t.Errorf("lone search: action %v", rep.State.Action)
	}

	// contenteditable: kind, caret and its text (textinput_ce_test.go)
	tp.click("ce")
	rep = rec.wait(t, "ce", func(r TextInputReport) bool { return r.Focused && r.HasText && r.State.Text == "ce" })
	if !rep.State.Multiline || rep.State.Kind != platform.TextInputText {
		t.Errorf("ce: %+v", rep.State)
	}

	// focus() in a slow click handler is a user gesture
	tp.click("late")
	rep = rec.wait(t, "late focus", func(r TextInputReport) bool {
		return r.HasText && r.State.Kind == platform.TextInputText && r.State.Text == ""
	})
	if !rep.Gesture || rep.State.Action != platform.ActionGo {
		t.Errorf("late focus: gesture %v action %v", rep.Gesture, rep.State.Action)
	}

	// focus() from a timer long after any gesture is not
	tp.do(func(d *Doc) {
		for _, x := range tp.Page.allDocs() {
			x.lastActivation = time.Time{}
		}
	})
	tp.Eval(`document.getElementById('b').focus()`)
	rep = rec.wait(t, "script focus", func(r TextInputReport) bool { return r.State.Kind == platform.TextInputEmail })
	if rep.Gesture {
		t.Errorf("script focus without activation reported as a gesture")
	}

	// blur: not focused
	tp.Eval(`document.activeElement.blur()`)
	rec.wait(t, "blurred", func(r TextInputReport) bool { return !r.Focused })
}

func TestTextInputLongValueWindow(t *testing.T) {
	long := strings.Repeat("xxxxxxxxx\n", 500) + "€" + strings.Repeat("yyyyyyyyy\n", 500)
	s := newServer(t, map[string]string{"/p": `<!DOCTYPE html><meta charset=utf-8><body style="margin:0"><textarea id=t style="width:300px;height:100px">` + long + `</textarea>`})
	rec := &tiRecorder{}
	tp := newWebPage(t, rec.config)
	tp.load(s.URL + "/p")
	tp.click("t")
	rec.wait(t, "focused", func(r TextInputReport) bool { return r.HasText })
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: 10001, End: 10001})
	rep := rec.wait(t, "at the end", func(r TextInputReport) bool { return r.State.SelStart == 10001 })
	st := rep.State
	if len(st.Text) > platform.MaxTextInputText {
		t.Fatalf("text window %d bytes", len(st.Text))
	}
	// the caret (at the end) is inside the window, offsets consistent
	if st.SelStart != 10001 || st.TextStart+utf16Len16(st.Text) != 10001 {
		t.Errorf("window start %d len %d sel %d", st.TextStart, len([]rune(st.Text)), st.SelStart)
	}
	tp.SendInput(platform.TextEditEvent{Kind: platform.TextEditSelect, Start: 5000, End: 5001})
	rep = rec.wait(t, "middle", func(r TextInputReport) bool { return r.State.SelStart == 5000 })
	st = rep.State
	if i := st.SelStart - st.TextStart; i < 0 || i >= len([]rune(st.Text)) || []rune(st.Text)[i] != '€' {
		t.Errorf("window around the middle: start %d", st.TextStart)
	}
}

func TestRevealFocusedEditable(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<!DOCTYPE html><body style="margin:0">
<div style="height:500px"></div><input id=i style="height:30px;display:block"><div style="height:2000px"></div>`})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.click("i")
	tp.waitFor("focus", func(d *Doc) bool { return d.Document().Focused() == d.Document().GetElementByID("i") })
	// a keyboard opens: the page gets shorter, the field is under it
	tp.SendInput(platform.ResizeEvent{W: 800, H: 300})
	tp.RevealFocusedEditable()
	tp.waitFor("scrolled", func(d *Doc) bool {
		_, sy := d.Scroll()
		return sy > 200
	})
	tp.do(func(d *Doc) {
		bb, _ := d.Layout().BorderBox(d.Document().GetElementByID("i"))
		_, sy := d.Scroll()
		if bb.Min.Y-sy < 0 || bb.Max.Y-sy > 300 {
			t.Errorf("field not visible: %v at scroll %v", bb, sy)
		}
	})
}

func utf16Len16(s string) int {
	n := 0
	for _, c := range s {
		if c >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}
