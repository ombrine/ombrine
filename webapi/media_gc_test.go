package webapi_test

import (
	"runtime"
	"testing"
	"time"

	"browser/media/mediatest"
	"browser/webapi/webapitest"
)

// The window holds removed, idle media elements only weakly (media_gc.go).
// These guard the cases that must survive collections: an element moved
// within the document, a removed element the page still references, and
// a playing element that was never inserted and that the page dropped.

func forceGC() {
	for i := 0; i < 3; i++ {
		runtime.GC()
	}
}

func advanceMedia(e *webapitest.Env, d time.Duration) {
	for ; d > 0; d -= 100 * time.Millisecond {
		forceGC()
		e.Advance(100 * time.Millisecond)
		e.Wait(20*time.Millisecond, func() bool { return false })
	}
}

func TestMediaRemovedElementLifetime(t *testing.T) {
	mediatest.Register()
	e := webapitest.New(t, `<body><div id=a></div><div id=b></div></body>`)
	src := fakeDataURL(mediatest.Spec{Video: true, W: 32, H: 16, FPS: 10, Duration: 2 * time.Second})
	e.Run(`window.log = [];
	  var v = document.createElement('video');
	  v.muted = true;
	  v.src = '` + src + `';
	  a.appendChild(v);
	  v.play().then(() => log.push('playing'));`)
	waitJS(t, e, "log.includes('playing')")
	// moved within the document in one task: keeps playing
	e.Run(`b.appendChild(v)`)
	advanceMedia(e, 300*time.Millisecond)
	e.Expect("[v.isConnected, v.paused, v.currentTime > 0.2].join()", "true,false,true")
	// removed but still referenced: paused, kept through collections, and
	// it plays on from where it was once inserted again
	e.Run(`v.remove()`)
	advanceMedia(e, 300*time.Millisecond)
	e.Expect("v.paused", "true")
	e.Run(`window.t0 = v.currentTime`)
	advanceMedia(e, 500*time.Millisecond)
	e.Run(`a.appendChild(v); v.play().then(() => log.push('again'))`)
	waitJS(t, e, "log.includes('again')")
	advanceMedia(e, 300*time.Millisecond)
	e.Expect("[v.paused, v.currentTime > t0, v.readyState].join()", "false,true,4")

	// never inserted, playing, dropped by the page: plays to the end
	e.Run(`(() => {
	  const w = document.createElement('video');
	  w.muted = true;
	  w.src = '` + fakeDataURL(mediatest.Spec{Video: true, W: 32, H: 16, FPS: 10, Duration: time.Second}) + `';
	  w.onended = () => log.push('ended');
	  w.play();
	})()`)
	for i := 0; i < 40 && e.String("log.includes('ended')") != "true"; i++ {
		advanceMedia(e, 100*time.Millisecond)
	}
	e.Expect("log.includes('ended')", "true")
}
