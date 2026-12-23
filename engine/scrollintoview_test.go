package engine

import (
	"strings"
	"testing"
)

// Regression tests for scrolling a target into view (dogfood repros
// scrollintoview-nested-sidebar and scroll-margin-target-sticky-header).

func sivResult(t *testing.T, page string) string {
	t.Helper()
	s := newServer(t, map[string]string{"/p": page})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	tp.waitFor("result log", func(d *Doc) bool { return len(tp.logs.get("log RESULT ")) > 0 })
	return strings.Join(tp.logs.get("log RESULT "), "|")
}

// TestScrollIntoViewNestedScroller: scrollIntoView({block:'center'}) in a
// sticky overflow:auto sidebar scrolls the sidebar, not the viewport (it
// used to scroll the window by the entry's offset).
func TestScrollIntoViewNestedScroller(t *testing.T) {
	got := sivResult(t, `<!doctype html><html><head><style>
body{margin:0;display:flex} .side{position:sticky;top:0;width:220px;height:400px;overflow-y:auto}
.side a{display:block;height:30px} main{flex:1;height:3000px}
</style></head><body><nav class=side id=side></nav><main></main><script>
var s=document.getElementById('side');
for(var i=1;i<=120;i++){var a=document.createElement('a');a.textContent='Chapter '+i;if(i==40)a.className='active';s.appendChild(a)}
s.querySelector('.active').scrollIntoView({block:'center'});
var r=s.querySelector('.active').getBoundingClientRect();
console.log('RESULT '+Math.round(s.scrollTop)+' '+Math.round(r.top)+' '+Math.round(scrollY));
</script></body></html>`)
	// entry 40 spans 1170..1200; centred in a 400px scrollport: 985
	if got != "985 185 0" {
		t.Errorf("sidebar scrollTop/top/scrollY = %q, want \"985 185 0\"", got)
	}
}

// TestScrollMarginFragment: fragment navigation honours the target's
// scroll-margin-top (logical forms too) and the root's scroll-padding.
func TestScrollMarginFragment(t *testing.T) {
	got := sivResult(t, `<!doctype html><html><head><style>
body{margin:0} .f{height:1500px} h2{margin:0;height:30px}
#a{scroll-margin-top:64px} #b{scroll-margin-block-start:2em;font-size:10px}
</style></head><body><div class=f></div><h2 id=a>A</h2><div class=f></div><h2 id=b>B</h2><div class=f></div><script>
var out=[];
location.hash='#a'; out.push(Math.round(document.getElementById('a').getBoundingClientRect().top));
location.hash='#b'; out.push(Math.round(document.getElementById('b').getBoundingClientRect().top));
document.documentElement.style.scrollPaddingTop='100px';
location.hash='#a'; out.push(Math.round(document.getElementById('a').getBoundingClientRect().top));
out.push(getComputedStyle(document.getElementById('b')).scrollMarginTop);
console.log('RESULT '+out.join(' '));
</script></body></html>`)
	if got != "64 20 164 20px" {
		t.Errorf("target tops = %q, want \"64 20 164 20px\"", got)
	}
}

// TestScrollIntoViewSameOriginFrame: scrollIntoView inside a same-origin
// iframe scrolls the frame's viewport, then the embedding page.
func TestScrollIntoViewSameOriginFrame(t *testing.T) {
	got := sivResult(t, `<!doctype html><html><head><style>
html,body{margin:0} .f{height:1500px} iframe{display:block;width:300px;height:200px;border:0}
</style></head><body><div class=f></div>
<iframe id=fr srcdoc="<!doctype html><body style='margin:0'><div style='height:900px'></div><p id=x style='margin:0;height:20px'>x</p><div style='height:900px'></div>"></iframe>
<div class=f></div><script>
addEventListener('load',function(){
  var fw=document.getElementById('fr').contentWindow;
  fw.document.getElementById('x').scrollIntoView({block:'end'});
  console.log('RESULT '+Math.round(fw.scrollY)+' '+Math.round(scrollY)+' '+Math.round(document.getElementById('fr').getBoundingClientRect().bottom)+' '+innerHeight);
});
</script></body></html>`)
	// frame doc: x ends at 920, frame viewport 200 tall -> 720; the frame
	// (1500..1700 in the page) then ends at the 600px viewport bottom
	if got != "720 1100 600 600" {
		t.Errorf("frame scrollY/page scrollY/frame bottom/innerHeight = %q, want \"720 1100 600 600\"", got)
	}
}

// TestScrollIntoViewFixedAncestor: focus() and scrollIntoView() on an
// element inside a position:fixed box (its own transform included: the
// wapo paywall drawer, the airbnb cookie banner) never scroll the
// viewport, which cannot move the box; scroll containers inside it still
// scroll. A fixed box inside a transformed ancestor scrolls with the
// page, so the viewport does scroll for it. visibility:hidden elements
// are not focusable (focus() neither focuses nor scrolls).
func TestScrollIntoViewFixedAncestor(t *testing.T) {
	got := sivResult(t, `<!doctype html><html><head><style>
body{margin:0} .tall{height:5000px}
.fx{position:fixed;left:0;right:0;height:120px}
#d1{bottom:0;transform:translateY(100%)}
#d2{top:720px;translate:0 0}
#d2 .sc{overflow:auto;max-height:60px} #d2 .sc p{height:200px;margin:0}
#d3{top:900px}
#abs{position:absolute;top:2000px}
#tr{transform:translateZ(0);margin-top:3000px;height:10px}
#tr .fx{top:0}
#hid{visibility:hidden;position:absolute;top:4000px}
</style></head><body><div class=tall></div>
<div class=fx id=d1><button id=b1>drawer</button></div>
<div class=fx id=d2><div class=sc id=sc><p></p><button id=b2>banner</button></div></div>
<div class=fx id=d3><div id=abs><button id=b3>abs in fixed</button></div></div>
<div id=tr><div class=fx><button id=b4>fixed in transform</button></div></div>
<button id=hid>hidden</button>
<script>
var out=[], $=function(i){return document.getElementById(i)};
$('b1').focus(); out.push(scrollY, document.activeElement.id);
$('b2').focus(); out.push(scrollY, $('sc').scrollTop>0);
$('b3').focus(); out.push(scrollY);
$('b1').scrollIntoView(); out.push(scrollY);
$('hid').focus(); out.push(scrollY, document.activeElement.id);
$('b4').scrollIntoView(); out.push(scrollY>2000);
console.log('RESULT '+out.join(' '));
</script></body></html>`)
	if want := "0 b1 0 true 0 0 0 b3 true"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
