package engine

import (
	"strconv"
	"testing"

	"browser/dom"
)

// A modal dialog opened by script blocks the rest of the page: hit
// testing (elementFromPoint, agent hit tests) and real clicks never reach
// the content behind it, clicks inside it work, and closing it restores
// normal behaviour.
func TestModalDialogBlocksClicks(t *testing.T) {
	tp := loadPage(t, `<button id=behind onclick="log('behind')" style="display:block;width:300px;height:200px">behind</button>
<div style="position:fixed;left:0;top:250px;width:800px;height:100px;z-index:1000;background:#0f0" id=cover></div>
<dialog id=dlg><button id=in onclick="log('in')" style="width:100px;height:40px">in</button></dialog>`)
	bx, by := tp.center("behind")
	wantJS(t, tp, `document.elementFromPoint(150,100).id`, `"behind"`)
	tp.clickAt(bx, by)
	wantJS(t, tp, `L.join()`, `"behind"`)

	evalJS(tp, `document.getElementById('dlg').showModal()`)
	wantJS(t, tp, `document.querySelector('dialog:modal')?.id`, `"dlg"`)
	// the backdrop gives the dialog; the button behind is inert
	wantJS(t, tp, `document.elementFromPoint(150,100).id`, `"dlg"`)
	var hit *dom.Node
	tp.do(func(d *Doc) { hit = d.AgentHitTest(float64(bx), float64(by)) })
	if hit == nil || hit.ID() == "behind" {
		t.Errorf("agent hit test behind the modal dialog: %v", hit)
	}
	tp.clickAt(bx, by)
	ix, iy := tp.center("in")
	// the dialog paints (and hits) above the z-index 1000 cover
	wantJS(t, tp, `document.elementFromPoint(`+strconv.Itoa(ix)+`,`+strconv.Itoa(iy)+`).id`, `"in"`)
	tp.clickAt(ix, iy)
	wantJS(t, tp, `L.join()`, `"behind,in"`)
	// focus cannot go behind it
	wantJS(t, tp, `(document.getElementById('behind').focus(), document.activeElement.id)`, `"in"`)

	evalJS(tp, `document.getElementById('dlg').close()`)
	wantJS(t, tp, `document.querySelector('dialog:modal')`, `null`)
	wantJS(t, tp, `document.elementFromPoint(150,100).id`, `"behind"`)
	tp.clickAt(bx, by)
	wantJS(t, tp, `L.join()`, `"behind,in,behind"`)

	// Escape closes a modal dialog (a close request: cancel, then close)
	evalJS(tp, `document.getElementById('dlg').showModal()`)
	tp.key("Escape", 0)
	tp.idle()
	wantJS(t, tp, `[document.getElementById('dlg').open, document.querySelector(':modal')]`, `[false,null]`)
}
