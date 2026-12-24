package textgrid_test

import (
	"strings"
	"testing"
)

func TestCheckboxClearsStrayCheckmarkBullet(t *testing.T) {
	// Vertically centered checked checkbox beside a 2-line label (as in
	// about:settings): its painted checkmark stroke must not leave a stray
	// circle bullet ('◦') on the row above [x].
	g := ptRender(t, `<!doctype html><style>
body{margin:0;font-family:sans-serif}
.opt{display:flex;align-items:center;justify-content:space-between;padding:8px 16px;width:480px}
.lab{flex:1}
</style>
<div class="opt"><span class="lab">Save and fill addresses<br>Suggest saved names, emails, phone numbers and addresses in forms.</span><input type="checkbox" checked></div>
<div class="opt"><span class="lab">Block ads and trackers<br>Requests to ad and tracking servers are not made and placeholders are hidden.<br>Turn it off for one site.</span><input type="checkbox" checked></div>`, 80)
	txt := ptText(g)
	if !strings.Contains(txt, "[x]") {
		t.Fatalf("checked checkbox missing:\n%s", txt)
	}
	if strings.ContainsRune(txt, '◦') {
		t.Fatalf("stray circle bullet left by checkbox checkmark:\n%s", txt)
	}
}

func TestMultiSelectDoesNotBracketMiddleRow(t *testing.T) {
	g := ptRender(t, `<!doctype html><select multiple>
<option selected>Apple</option>
<option>Banana</option>
<option>Cherry</option>
</select>`, 40)
	txt := ptText(g)
	if strings.Contains(txt, "[Banana") {
		t.Fatalf("multi-select bracketed unselected middle option:\n%s", txt)
	}
}
