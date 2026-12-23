package engine

import (
	"testing"

	"browser/html"
	"browser/platform"
)

// User clipboard commands fire copy/cut/paste ClipboardEvents with a
// working clipboardData, in text controls and in contenteditable
// (dogfood: paste did nothing in lexical and corrupted prosemirror
// documents).

const clipLog = `<script>
function dt(d){return d?'['+[].join.call(d.types,'+')+']':'null'}
['copy','cut','paste','beforeinput','input'].forEach(function(t){window.addEventListener(t,function(e){
  var s=t+':'+(e.target.id||e.target.nodeName)+':'+e.constructor.name;
  if(e.clipboardData!==undefined)s+=':'+dt(e.clipboardData)+':'+(e.clipboardData?e.clipboardData.getData('text/plain'):'');
  if(t=='beforeinput'||t=='input')s+=':'+e.inputType+':'+e.data+':'+dt(e.dataTransfer);
  log(s)})});
</script>`

func TestClipboardEventsTextControl(t *testing.T) {
	clip := &memClipboard{}
	tp := loadPage(t, `<textarea id=ta>alpha bravo</textarea><input id=in value="xyz">`+clipLog)
	tp.do(func(d *Doc) { d.ds.p.cfg.Clipboard = clip })
	tp.click("ta")
	tp.key("a", platform.ModCtrl)
	tp.key("c", platform.ModCtrl)
	wantJS(t, tp, "L.join('|')", `"copy:ta:ClipboardEvent:[]:"`)
	if clipOf(tp, clip) != "alpha bravo" {
		t.Errorf("clipboard %q after copy", clipOf(tp, clip))
	}
	// the page supplies the data and cancels: its text is written
	tp.Eval(`L.length=0;ta.addEventListener('copy',function(e){e.clipboardData.setData('text/plain','[js]'+ta.value.slice(ta.selectionStart,ta.selectionEnd));e.preventDefault()},{once:true})`)
	tp.idle()
	tp.key("c", platform.ModCtrl)
	wantJS(t, tp, "L.join('|')", `"copy:ta:ClipboardEvent:[text/plain]:[js]alpha bravo"`)
	if clipOf(tp, clip) != "[js]alpha bravo" {
		t.Errorf("clipboard %q after a canceled copy with setData", clipOf(tp, clip))
	}
	// paste: the event carries the text; not canceled, the text goes in
	// through beforeinput/input
	tp.Eval(`L.length=0`)
	tp.idle()
	tp.key("End", 0)
	tp.key("v", platform.ModCtrl)
	wantJS(t, tp, "ta.value", `"alpha bravo[js]alpha bravo"`)
	wantJS(t, tp, "L.join('|')", `"paste:ta:ClipboardEvent:[text/plain]:[js]alpha bravo|beforeinput:ta:InputEvent:insertFromPaste:[js]alpha bravo:null|input:ta:InputEvent:insertFromPaste:[js]alpha bravo:null"`)
	// a canceled paste inserts nothing
	tp.Eval(`L.length=0;ta.addEventListener('paste',function(e){e.preventDefault()},{once:true})`)
	tp.idle()
	tp.key("v", platform.ModCtrl)
	wantJS(t, tp, "[ta.value,L.join('|')]", `["alpha bravo[js]alpha bravo","paste:ta:ClipboardEvent:[text/plain]:[js]alpha bravo"]`)
	// cut: event, then the selection is written and deleted
	tp.click("in")
	tp.key("a", platform.ModCtrl)
	tp.Eval(`L.length=0`)
	tp.idle()
	tp.key("x", platform.ModCtrl)
	wantJS(t, tp, "[document.getElementById('in').value,L.join('|')]", `["","cut:in:ClipboardEvent:[]:|beforeinput:in:InputEvent:deleteByCut:null:null|input:in:InputEvent:deleteByCut:null:null"]`)
	if clipOf(tp, clip) != "xyz" {
		t.Errorf("clipboard %q after cut", clipOf(tp, clip))
	}
	// a canceled cut deletes nothing and writes nothing (no data set)
	tp.Eval(`L.length=0;var i2=document.getElementById('in');i2.value='keep';i2.select();i2.addEventListener('cut',function(e){e.preventDefault()},{once:true})`)
	tp.idle()
	tp.key("x", platform.ModCtrl)
	wantJS(t, tp, "[document.getElementById('in').value,L.join('|')]", `["keep","cut:in:ClipboardEvent:[]:"]`)
	if clipOf(tp, clip) != "xyz" {
		t.Errorf("clipboard %q after a canceled cut", clipOf(tp, clip))
	}
	// a kept clipboardData reads nothing after the event
	tp.Eval(`L.length=0;var kept;i2.addEventListener('paste',function(e){kept=e.clipboardData;e.preventDefault()},{once:true})`)
	tp.idle()
	tp.key("v", platform.ModCtrl)
	wantJS(t, tp, "kept.getData('text/plain')", `""`)
}

// An editor that copies its own formats (lexical: text/html plus
// application/x-lexical-editor) and handles paste itself gets every format
// back in the paste event, and its handled paste inserts nothing natively.
func TestClipboardEventsEditorFormats(t *testing.T) {
	clip := &memClipboard{}
	tp := loadPage(t, ceBox+`<p id=p1>golf hotel</p></div>`+clipLog+`<script>
ed.addEventListener('copy',function(e){var s=getSelection().toString();
  e.clipboardData.setData('text/plain',s);e.clipboardData.setData('text/html','<b>'+s+'</b>');
  e.clipboardData.setData('application/x-lexical-editor','{"n":"'+s+'"}');e.preventDefault()});
ed.addEventListener('paste',function(e){var d=e.clipboardData;
  log('got:'+d.getData('application/x-lexical-editor')+':'+d.getData('text/html'));e.preventDefault()});
</script>`)
	tp.do(func(d *Doc) { d.ds.p.cfg.Clipboard = clip })
	tp.click("p1")
	tp.key("a", platform.ModCtrl)
	tp.Eval(`L.length=0`)
	tp.idle()
	tp.key("c", platform.ModCtrl)
	wantJS(t, tp, "L.join('|')", `"copy:ed:ClipboardEvent:[text/plain+text/html+application/x-lexical-editor]:golf hotel"`)
	if clipOf(tp, clip) != "golf hotel" {
		t.Errorf("clipboard %q", clipOf(tp, clip))
	}
	tp.key("End", platform.ModCtrl)
	tp.Eval(`L.length=0`)
	tp.idle()
	tp.key("v", platform.ModCtrl)
	wantJS(t, tp, "L.join('|')", `"got:{\"n\":\"golf hotel\"}:<b>golf hotel</b>|paste:p1:ClipboardEvent:[text/plain+text/html+application/x-lexical-editor]:golf hotel"`)
	wantJS(t, tp, "ed.innerHTML", `"<p id=\"p1\">golf hotel</p>"`)
	// the system clipboard changed meanwhile (a copy in another
	// application): only its text is offered
	tp.do(func(*Doc) { clip.s = "other" })
	tp.Eval(`L.length=0`)
	tp.idle()
	tp.key("v", platform.ModCtrl)
	wantJS(t, tp, "L[1]", `"paste:p1:ClipboardEvent:[text/plain]:other"`)
}

// Default paste into contenteditable: beforeinput insertFromPaste (data
// null, the content in dataTransfer), sanitized HTML insertion, input.
func TestClipboardEventsContentEditablePasteHTML(t *testing.T) {
	clip := &memClipboard{}
	tp := loadPage(t, ceBox+`<p id=p1>ab</p></div><div id=src>copy <b id=bb>bold</b> me</div>`+clipLog+`<script>
src.addEventListener('copy',function(e){e.clipboardData.setData('text/plain','x y');
  e.clipboardData.setData('text/html','<meta charset=utf-8><b onclick="alert(1)">x</b><script>bad()<\/script><img src="javascript:alert(1)"><a href="javascript:alert(2)">y</a><svg><circle/></svg>');e.preventDefault()},{once:true});
</script>`)
	tp.do(func(d *Doc) { d.ds.p.cfg.Clipboard = clip })
	tp.Eval(`getSelection().selectAllChildren(src)`)
	tp.idle()
	tp.key("c", platform.ModCtrl)
	tp.click("p1")
	tp.key("End", 0)
	tp.Eval(`L.length=0`)
	tp.idle()
	tp.key("v", platform.ModCtrl)
	wantJS(t, tp, "ed.innerHTML", `"<p id=\"p1\">ab<b>x</b><a>y</a></p>"`)
	wantJS(t, tp, "L.join('|')", `"paste:p1:ClipboardEvent:[text/plain+text/html]:x y|beforeinput:ed:InputEvent:insertFromPaste:null:[text/plain+text/html]|input:ed:InputEvent:insertFromPaste:null:[text/plain+text/html]"`)
	// blocks split the caret's paragraph
	tp.do(func(*Doc) { clip.s = "" })
	tp.Eval(`src.addEventListener('copy',function(e){e.clipboardData.setData('text/plain','1 2');e.clipboardData.setData('text/html','one<p>two</p><p>three</p>four');e.preventDefault()},{once:true});
ed.innerHTML='<p id=p2>AB</p>';ed.blur();getSelection().selectAllChildren(src)`)
	tp.idle()
	tp.key("c", platform.ModCtrl)
	tp.Eval(`ed.focus();getSelection().collapse(document.getElementById('p2').firstChild,1)`)
	tp.idle()
	tp.key("v", platform.ModCtrl)
	wantJS(t, tp, "ed.innerHTML", `"<p id=\"p2\">Aone</p><p>two</p><p>three</p><p>fourB</p>"`)
	tp.typeText("Z")
	wantJS(t, tp, "ed.textContent", `"AonetwothreefourZB"`)
	// the default copy of a page selection writes its text (and HTML,
	// which pastes the bold back)
	tp.Eval(`ed.innerHTML='<p id=p3>Q</p>';ed.blur();getSelection().selectAllChildren(document.getElementById('bb'))`)
	tp.idle()
	tp.key("c", platform.ModCtrl)
	if clipOf(tp, clip) != "bold" {
		t.Errorf("clipboard %q after a default copy", clipOf(tp, clip))
	}
	tp.Eval(`ed.focus();getSelection().collapse(document.getElementById('p3').firstChild,1)`)
	tp.idle()
	tp.key("v", platform.ModCtrl)
	wantJS(t, tp, "ed.innerHTML", `"<p id=\"p3\">Q<b>bold</b></p>"`)
}

// Plain text paste into contenteditable still works without HTML, and a
// plaintext-only host never gets markup.
func TestClipboardEventsContentEditablePlain(t *testing.T) {
	clip := &memClipboard{s: "one\ntwo"}
	tp := loadPage(t, `<div id=ed contenteditable=plaintext-only style="width:400px;min-height:40px">x</div>`+clipLog)
	tp.do(func(d *Doc) { d.ds.p.cfg.Clipboard = clip })
	tp.click("ed")
	tp.key("End", 0)
	tp.Eval(`L.length=0`)
	tp.idle()
	tp.key("v", platform.ModCtrl)
	wantJS(t, tp, "[ed.textContent,ed.getElementsByTagName('br').length>0]", `["xonetwo",true]`)
	wantJS(t, tp, "L[0]+'|'+L[1]", `"paste:ed:ClipboardEvent:[text/plain]:one\ntwo|beforeinput:ed:InputEvent:insertFromPaste:null:[text/plain]"`)
}

func TestPasteSanitizer(t *testing.T) {
	tp := loadPage(t, ceBox+`</div>`)
	tp.do(func(d *Doc) {
		host := d.ds.doc.GetElementByID("ed")
		cases := []struct{ in, want string }{
			{`<b onclick=x style="color:red">a</b>`, `<b style="color:red">a</b>`},
			{`<iframe src=x></iframe><object></object><style>p{}</style><template>t</template>z`, `z`},
			{`<custom-el><i>k</i></custom-el>`, `<i>k</i>`},
			{`<a href="https://e.com/" target=_blank id=q class=c>l</a>`, `<a href="https://e.com/">l</a>`},
			{`<a href=" JaVaScRiPt:alert(1)">l</a><a href="vbscript:x">m</a>`, `<a>l</a><a>m</a>`},
			{`<img src="data:image/png;base64,AA" onerror=x><img src="data:text/html,x"><img>`, `<img src="data:image/png;base64,AA">`},
			{`<form><input value=v>f</form><math><mi>x</mi></math><!--c-->`, `f`},
			{`<html><body><!--StartFragment--><p>in</p><!--EndFragment--></body></html>`, `<p>in</p>`},
		}
		for _, c := range cases {
			var got string
			for _, n := range d.ds.pasteFragment(host, c.in) {
				f := d.ds.doc.CreateDocumentFragment()
				_ = f.AppendChild(n)
				got += html.SerializeChildren(f)
			}
			if got != c.want {
				t.Errorf("paste %q = %q, want %q", c.in, got, c.want)
			}
		}
	})
}

// clipOf reads the test clipboard once the page handled the queued input.
func clipOf(tp *testPage, clip *memClipboard) string {
	tp.idle()
	var s string
	tp.do(func(*Doc) { s = clip.s })
	return s
}

// A paste handler that inserts the text itself with
// execCommand('insertText') (the common plain-text paste pattern), and
// execCommand insertHTML/delete at an editing host's selection; execCommand
// edits fire input but no beforeinput.
func TestExecCommandEditing(t *testing.T) {
	clip := &memClipboard{s: "alpha"}
	tp := loadPage(t, ceBox+`<p id=p1>golf</p></div><input id=in value="ab">`+clipLog+`<script>
ed.addEventListener('paste',function(e){e.preventDefault();log('exec:'+document.execCommand('insertText',false,e.clipboardData.getData('text/plain')))});
document.getElementById('in').addEventListener('paste',function(e){e.preventDefault();document.execCommand('insertText',false,'<'+e.clipboardData.getData('text')+'>')});
</script>`)
	tp.do(func(d *Doc) { d.ds.p.cfg.Clipboard = clip })
	tp.click("p1")
	tp.key("End", 0)
	tp.Eval(`L.length=0`)
	tp.idle()
	tp.key("v", platform.ModCtrl)
	wantJS(t, tp, "ed.innerHTML", `"<p id=\"p1\">golfalpha</p>"`)
	wantJS(t, tp, "L.join('|')", `"input:ed:InputEvent:insertText:alpha:null|exec:true|paste:p1:ClipboardEvent:[text/plain]:alpha"`)
	wantJS(t, tp, "[document.queryCommandSupported('insertText'),document.execCommand('insertHTML',false,'<i>it</i>'),ed.innerHTML]", `[true,true,"<p id=\"p1\">golfalpha<i>it</i></p>"]`)
	wantJS(t, tp, "[document.execCommand('delete'),ed.textContent]", `[true,"golfalphai"]`)
	tp.click("in")
	tp.key("End", 0)
	tp.key("v", platform.ModCtrl)
	wantJS(t, tp, "document.getElementById('in').value", `"ab<alpha>"`)
	// nothing editable: false
	wantJS(t, tp, "(document.activeElement.blur(),getSelection().removeAllRanges(),document.execCommand('insertText',false,'x'))", `false`)
}

// Outside editable content the events still fire (canvas apps copy and
// paste their own objects): copy without a selection, paste at the body.
func TestClipboardEventsDocument(t *testing.T) {
	clip := &memClipboard{s: "pasted"}
	tp := loadPage(t, `<canvas id=c width=100 height=50></canvas>`+clipLog+`<script>
document.addEventListener('copy',function(e){e.clipboardData.setData('text/plain','shapes');e.preventDefault()});
</script>`)
	tp.do(func(d *Doc) { d.ds.p.cfg.Clipboard = clip })
	tp.click("c")
	tp.key("v", platform.ModCtrl)
	wantJS(t, tp, "L.join('|')", `"paste:BODY:ClipboardEvent:[text/plain]:pasted"`)
	tp.key("c", platform.ModCtrl)
	if got := clipOf(tp, clip); got != "shapes" {
		t.Errorf("clipboard %q", got)
	}
	wantJS(t, tp, "L[1]", `"copy:BODY:ClipboardEvent:[text/plain]:shapes"`)
}
