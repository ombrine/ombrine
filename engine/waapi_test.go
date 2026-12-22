package engine

import (
	"strconv"
	"strings"
	"testing"
)

// The engine runs "update animations and send events" before and the
// pending animation tasks after the rAF callbacks, and renders script
// animations through the document's anim.Timeline.
func TestWebAnimationsAPI(t *testing.T) {
	s := newServer(t, map[string]string{
		"/a": `<div id=box style="width:100px;height:10px;background:red"></div><script>
var box = document.getElementById('box');
var a = box.animate({width: ['100px', '300px']}, {duration: 400, easing: 'linear', fill: 'forwards'});
a.ready.then(function(){ console.log('ready:' + a.playState + ':' + (a.startTime !== null)) });
a.finished.then(function(){ console.log('finished:' + Math.round(box.getBoundingClientRect().width) + ':' + getComputedStyle(box).width) });
a.onfinish = function(e){ console.log('onfinish:' + e.currentTime + ':' + (e instanceof AnimationPlaybackEvent)) };
var order = [];
requestAnimationFrame(function(){ order.push('raf') });
var b = box.animate(null, 1000);
b.oncancel = function(){ order.push('cancel') };
b.cancel();
setTimeout(function(){
  console.log('mid:' + Math.round(box.getBoundingClientRect().width) + ':' + Math.round(a.currentTime));
}, 200);
setTimeout(function(){ console.log('order:' + order.join()) }, 100);
</script>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/a")
	tp.waitFor("ready", func(d *Doc) bool { return tp.logs.has("log ready:running:true") })
	tp.waitFor("order", func(d *Doc) bool { return tp.logs.has("log order:cancel,raf") })
	tp.waitFor("finished", func(d *Doc) bool { return tp.logs.has("log finished:300:300px") })
	tp.waitFor("onfinish", func(d *Doc) bool { return tp.logs.has("log onfinish:400:true") })
	tp.waitFor("mid sample", func(d *Doc) bool { return len(tp.logs.get("log mid:")) > 0 })
	l := tp.logs.get("log mid:")[0]
	f := strings.Split(strings.TrimPrefix(l, "mid:"), ":")
	if len(f) != 2 {
		t.Fatalf("bad sample %q", l)
	}
	w, _ := strconv.Atoi(f[0])
	ct, _ := strconv.Atoi(f[1])
	// the rendered width follows the animation's current time
	if want := 100 + ct/2; ct < 400 && (w < want-20 || w > want+20) {
		t.Errorf("width %d at current time %d, want about %d", w, ct, want)
	}
}
