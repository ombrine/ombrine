package engine

import (
	"strings"
	"testing"

	"browser/dom"
	"browser/textgrid"
)

// newTextWebPage loads body in a text-mode page with scripts.
func newTextWebPage(t *testing.T, body string) (*testPage, *server) {
	t.Helper()
	s := newServer(t, map[string]string{"/p": `<!doctype html><html><head>
<script>window.L=[];function log(s){L.push(String(s))}</script></head><body>` + body + `</body></html>`})
	tp := newWebPage(t, func(c *Config) {
		c.Width, c.Height = int(60*textgrid.CellW), int(20*textgrid.CellH)
		c.Fonts = TextFonts()
		c.TextMode = true
	})
	tp.load(s.URL + "/p")
	return tp, s
}

// textElem returns the element with id (on the page loop).
func textElem(d *Doc, id string) *dom.Node {
	if d.ds == nil || d.ds.doc == nil {
		return nil
	}
	return d.ds.doc.GetElementByID(id)
}

// Enter in a text field (TextSubmit) dispatches keydown, keypress and
// keyup like a real Enter: a search box acting on keydown works, and a
// cancelled keydown stops the implicit submission.
func TestTextSubmitKeyEvents(t *testing.T) {
	tp, s := newTextWebPage(t, `<input id=q value=laptop><p id=out>none</p>
<form id=f action="/echo"><input id=g name=g value=x></form>
<script>
q.addEventListener("keydown",function(e){log("down:"+e.key+":"+e.keyCode);if(e.key==="Enter")out.textContent="Searched for: "+q.value});
q.addEventListener("keypress",function(e){log("press:"+e.key+":"+e.charCode)});
q.addEventListener("keyup",function(e){log("up:"+e.key)});
g.addEventListener("keydown",function(e){if(window.block)e.preventDefault()});
</script>`)
	tp.do(func(d *Doc) { d.TextSubmit(textElem(d, "q")) })
	tp.idle()
	wantJS(t, tp, "L.join()", `"down:Enter:13,press:Enter:13,up:Enter"`)
	wantJS(t, tp, "out.textContent", `"Searched for: laptop"`)
	wantJS(t, tp, "document.activeElement.id", `"q"`)

	// a cancelled keydown: no submission
	tp.Eval("window.block=true")
	tp.idle()
	tp.do(func(d *Doc) { d.TextSubmit(textElem(d, "g")) })
	tp.idle()
	if u := tp.url(); strings.Contains(u, "/echo") {
		t.Fatalf("cancelled Enter submitted the form: %s", u)
	}
	// not cancelled: the form is submitted
	tp.Eval("window.block=false")
	tp.idle()
	tp.do(func(d *Doc) { d.TextSubmit(textElem(d, "g")) })
	tp.waitFor("form submission", func(d *Doc) bool { return strings.HasPrefix(d.URL(), s.URL+"/echo") })
}

// TextActivate on a read-only field still focuses and clicks it (date
// and passenger pickers open on click).
func TestTextActivateReadOnly(t *testing.T) {
	tp, _ := newTextWebPage(t, `<input id=d readonly value="Choose your dates">
<script>d.addEventListener("focus",function(){log("focus")});d.addEventListener("click",function(){log("click")});</script>`)
	tp.do(func(d *Doc) { d.TextActivate(textElem(d, "d")) })
	tp.idle()
	wantJS(t, tp, "L.join()", `"focus,click"`)
}
