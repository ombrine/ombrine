package engine

import (
	"strings"
	"testing"

	"browser/platform"
)

// A click on a label dispatches the synthetic click on every labeled
// control, text inputs included (booking.com's mobile destination field:
// a readonly input in a label whose click listener opens a search sheet
// and focuses the sheet's input, which an Android keyboard then composes
// into).
func TestLabelClickTextControlAndComposition(t *testing.T) {
	s := newServer(t, map[string]string{
		"/p": `<!DOCTYPE html><body style="margin:0">
<label id=lab style="display:block;width:300px;height:40px"><span id=sp>Enter destination</span>
<input id=ro readonly name=ss placeholder="Around current location"></label>
<label id=sl style="display:block;height:30px">Country <select id=sel><option>A<option>B</select></label>
<div id=sheet style="display:none"><input id=q style="font-size:20px;width:300px"></div>
<script>
var ro = document.getElementById('ro'), q = document.getElementById('q');
ro.addEventListener('click', function(e){
  console.log('click:ro:' + e.isTrusted);
  document.getElementById('sheet').style.display = 'block';
  setTimeout(function(){ q.focus(); }, 0);
});
document.getElementById('sel').addEventListener('click', function(e){ console.log('click:sel:' + e.isTrusted); });
q.addEventListener('input', function(e){ console.log('input:' + e.inputType + ':' + e.isComposing + ':' + q.value); });
q.addEventListener('beforeinput', function(e){ e.preventDefault(); console.log('beforeinput:' + e.inputType + ':' + e.cancelable); });
q.addEventListener('compositionend', function(e){ console.log('compositionend:' + e.data); });
</script>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.click("sp")
	tp.waitFor("synthetic click on the text input", func(d *Doc) bool { return hasLog(tp, "click:ro:true") })
	tp.waitFor("sheet input focused", func(d *Doc) bool {
		f := d.Document().Focused()
		return f != nil && f.ID() == "q"
	})
	// Gboard-style composition: each update is in the value, with
	// composing input events (beforeinput is not cancelable)
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionStart})
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "L", Cursor: 1})
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "Ly", Cursor: 2})
	tp.waitFor("composing value", func(d *Doc) bool { return hasLog(tp, "input:insertCompositionText:true:Ly") })
	if !hasLog(tp, "beforeinput:insertCompositionText:false") {
		t.Errorf("composition beforeinput: %v", tp.logs.get("log "))
	}
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionEnd})
	tp.SendInput(platform.KeyEvent{Key: "Lyon", Text: "Lyon", Down: true})
	tp.SendInput(platform.KeyEvent{Key: "Lyon"})
	tp.waitFor("committed", func(d *Doc) bool { return hasLog(tp, "compositionend:Lyon") })
	tp.do(func(d *Doc) {
		if v := d.Document().GetElementByID("q").Value(); v != "Lyon" {
			t.Errorf("value %q, want Lyon", v)
		}
	})
	// a label of a select: focus and the click event, no popup
	tp.click("sl")
	tp.waitFor("click on the select", func(d *Doc) bool { return hasLog(tp, "click:sel:true") })
	if open, _, _ := tp.popupState(); open {
		t.Error("a click on the label opened the select's popup")
	}
	// label.click() from script: the control's click is untrusted
	tp.Eval(`document.getElementById('lab').click()`)
	tp.waitFor("untrusted synthetic click", func(d *Doc) bool { return hasLog(tp, "click:ro:false") })
	n := 0
	for _, l := range tp.logs.get("log ") {
		if strings.HasPrefix(l, "click:ro:") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d clicks on the input, want 2: %v", n, tp.logs.get("log "))
	}
}
