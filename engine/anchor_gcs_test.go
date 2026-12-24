package engine

import (
	"strings"
	"testing"
)

// anchorGCSPage reads getComputedStyle of an anchor-positioned box
// across a custom-property change on an ancestor (its descendants are
// rebased in place by the style resolver) and a paint-level change of
// the box, synchronously and after rendering updates.
const anchorGCSPage = `<!doctype html><style>body{margin:0}#a{anchor-name:--a;height:30px}
#tip{position:absolute;position-anchor:--a;top:anchor(bottom);color:rgb(1,2,3)}</style>
<div id=p style="--x:1"><div id=a></div><div id=tip></div></div>
<script>
var tip = document.getElementById('tip'), p = document.getElementById('p'), cs = getComputedStyle(tip), out = [];
function read() { out.push([cs.getPropertyValue('--x').trim(), cs.top, cs.color].join('|')); }
function frame(f) { requestAnimationFrame(function () { setTimeout(f, 0); }); }
frame(function () {
  read();
  p.style.setProperty('--x', '2');
  read();
  frame(function () {
    read();
    tip.style.color = 'rgb(4, 5, 6)';
    read();
    frame(function () { read(); console.log('R ' + out.join(' ')); });
  });
});
</script>`

// TestAnchoredComputedStyleCurrent: the placement values come from
// layout, everything else from the current style (webapi/cssom.go
// substitutes layout's AnchoredStyle).
func TestAnchoredComputedStyleCurrent(t *testing.T) {
	s := newServer(t, map[string]string{"/a": anchorGCSPage})
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	tp.waitFor("result", func(*Doc) bool { return len(tp.logs.get("log R ")) > 0 })
	got := strings.Join(tp.logs.get("log R "), "")
	want := "1|30px|rgb(1, 2, 3) 2|30px|rgb(1, 2, 3) 2|30px|rgb(1, 2, 3) 2|30px|rgb(4, 5, 6) 2|30px|rgb(4, 5, 6)"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
