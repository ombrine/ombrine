package engine

import (
	"strconv"
	"strings"
	"testing"
)

func TestWebCSSTransitionsAndAnimations(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a": `<style>
#box { width: 100px; height: 10px; background: red; transition: width 300ms linear; }
#box.wide { width: 300px; }
@keyframes spin { from { opacity: 0 } to { opacity: 1 } }
#anim { animation: spin 200ms linear 2; height: 5px }
</style><div id=box></div><div id=anim></div><script>
var box = document.getElementById('box');
box.addEventListener('transitionend', function(e){ console.log('tend:' + e.propertyName + ':' + (e instanceof TransitionEvent)) });
var a = document.getElementById('anim');
a.addEventListener('animationstart', function(e){ console.log('astart:' + e.animationName) });
a.addEventListener('animationiteration', function(e){ console.log('aiter:' + e.animationName) });
a.addEventListener('animationend', function(e){ console.log('aend:' + e.animationName + ':' + (e instanceof AnimationEvent)) });
requestAnimationFrame(function(){ requestAnimationFrame(function(){
  box.className = 'wide';
  var t0 = performance.now();
  setTimeout(function(){ console.log('mid:' + Math.round(box.getBoundingClientRect().width) + ':' + Math.round(performance.now() - t0)) }, 150);
}) });
</script>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	tp.waitFor("transitionend", func(d *Doc) bool { return tp.logs.has("log tend:width:true") })
	tp.waitFor("animationend", func(d *Doc) bool { return tp.logs.has("log aend:spin:true") })
	// the 150 ms timer may run after the transition events under load
	tp.waitFor("mid-transition sample", func(d *Doc) bool { return len(tp.logs.get("log mid:")) > 0 })
	if !tp.logs.has("log astart:spin") || !tp.logs.has("log aiter:spin") {
		t.Errorf("missing animation events: %v", tp.logs.get("log "))
	}
	l := tp.logs.get("log mid:")[0]
	f := strings.Split(strings.TrimPrefix(l, "mid:"), ":")
	if len(f) != 2 {
		t.Fatalf("bad sample %q", l)
	}
	w, _ := strconv.Atoi(f[0])
	late, _ := strconv.Atoi(f[1]) // ms since the class change
	// The transition starts in the rendering step that ran the class
	// change, so a sample taken well before 300 ms is strictly between the
	// end points. A late timer (loaded machine, race detector) can sample
	// after the end: then only the range is checked.
	switch {
	case w < 100 || w > 300:
		t.Errorf("width mid-transition = %d (after %d ms), want within [100, 300]", w, late)
	case late <= 240 && (w <= 100 || w >= 290):
		t.Errorf("width mid-transition = %d after %d ms, want strictly between 100 and 290", w, late)
	}
}

// The first style a script computes is already a before-change style:
// the timeline is installed with the resolver, not at the first rendering
// step (testharness tests change styles synchronously before it).
func TestTransitionFromFirstScriptStyle(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a": `<div id=d style="width: 10px"></div><script>
var d = document.getElementById('d');
getComputedStyle(d).width;
d.style.transition = 'width 100s linear -50s';
d.style.width = '30px';
console.log('w:' + getComputedStyle(d).width);
</script>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	tp.waitFor("sample", func(d *Doc) bool { return len(tp.logs.get("log w:")) > 0 })
	if got := tp.logs.get("log w:")[0]; got != "20px" {
		t.Errorf("transition sampled from the first script style = %q, want 20px", got)
	}
}
