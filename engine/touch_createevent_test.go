package engine

import "testing"

// TestCreateEventTouchEvent: document.createEvent("TouchEvent") works
// where touch events are enabled and throws NotSupportedError elsewhere,
// as in Chromium (feature detection; TikTok's security SDK calls it on
// phones and failed with our mobile emulation).
func TestCreateEventTouchEvent(t *testing.T) {
	tp := loadTouchPage(t, `<div id=d></div>`)
	wantJS(t, tp, `(function(){var e=document.createEvent('TouchEvent');e.initEvent('touchstart',true,true);
return [e instanceof TouchEvent, e instanceof UIEvent, e.touches.length, e.type, e.bubbles]})()`, `[true,true,0,"touchstart",true]`)

	s := newServer(t, map[string]string{"/p": `<!doctype html><body>x</body>`})
	dp := newWebPage(t)
	dp.load(s.URL + "/p")
	wantJS(t, dp, `(function(){try{document.createEvent('TouchEvent');return 'created'}catch(x){return x.name}})()`, `"NotSupportedError"`)
}
