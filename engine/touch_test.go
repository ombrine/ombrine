package engine

import (
	"math/rand"
	"testing"
	"time"

	"browser/platform"
)

func loadTouchPage(t *testing.T, body string) *testPage {
	t.Helper()
	s := newServer(t, map[string]string{"/p": `<!doctype html><html><head><style>html,body{margin:0}body{font:16px/20px sans-serif}</style>
<script>window.L=[];function log(s){L.push(String(s))}</script></head><body>` + body + `</body></html>`})
	tp := newWebPage(t, func(c *Config) { c.MaxTouchPoints = 5 })
	tp.load(s.URL + "/p")
	tp.SendInput(platform.FocusEvent{Focused: true})
	return tp
}

func tpt(id int, x, y float64) platform.TouchPoint {
	return platform.TouchPoint{ID: id, X: x, Y: y, Pressure: 1, Radius: 10}
}

func tev(phase platform.TouchPhase, changed int, pts ...platform.TouchPoint) platform.TouchEvent {
	return platform.TouchEvent{Phase: phase, Changed: changed, Points: pts}
}

func (tp *testPage) touch(ev platform.TouchEvent, panning bool) TouchAck {
	tp.t.Helper()
	select {
	case a := <-tp.SendTouch(ev, panning):
		return a
	case <-time.After(testTimeout):
		tp.t.Fatal("no touch ack")
	}
	return TouchAck{}
}

const touchLogAll = `<script>["pointerover","pointerenter","pointerdown","gotpointercapture","pointermove","pointerup","pointercancel","lostpointercapture","pointerout","pointerleave","mousemove","mousedown","mouseup","click","contextmenu"].forEach(function(t){
document.addEventListener(t,function(e){log(t+":"+(e.target.id||e.target.nodeName)+(e.pointerType?":"+e.pointerType:""))},true)});
["touchstart","touchmove","touchend","touchcancel"].forEach(function(t){document.addEventListener(t,function(e){
log(t+":"+e.target.id+":"+e.touches.length+e.targetTouches.length+e.changedTouches.length+":"+e.cancelable+":"+(e.changedTouches[0].target.id))},{capture:true,passive:true})});</script>`

const twoBoxes = `<div id=a style="position:absolute;left:0;top:0;width:100px;height:100px"></div>
<div id=b style="position:absolute;left:200px;top:0;width:100px;height:100px"></div>`

func TestTouchDispatchSequence(t *testing.T) {
	tp := loadTouchPage(t, twoBoxes+touchLogAll)
	if a := tp.touch(tev(platform.TouchStart, 0, tpt(0, 50, 50)), false); a.Prevented || a.Allow != TouchAllowAll || a.Dropped {
		t.Errorf("touchstart ack = %+v", a)
	}
	tp.touch(tev(platform.TouchMove, -1, tpt(0, 250, 50)), false) // implicit capture: still a
	tp.touch(tev(platform.TouchEnd, 0, tpt(0, 250, 50)), false)
	tp.Tap(50, 50, 0)
	wantJS(t, tp, "L.join()", `"pointerover:a:touch,pointerenter:HTML:touch,pointerenter:BODY:touch,pointerenter:a:touch,pointerdown:a:touch,touchstart:a:111:true:a,`+
		`gotpointercapture:a:touch,pointermove:a:touch,touchmove:a:111:true:a,`+
		`pointerup:a:touch,lostpointercapture:a:touch,pointerout:a:touch,pointerleave:a:touch,pointerleave:BODY:touch,pointerleave:HTML:touch,touchend:a:001:true:a,`+
		`mousemove:a,mousedown:a,mouseup:a,click:a:touch"`)
}

func TestTouchPointerProps(t *testing.T) {
	tp := loadTouchPage(t, twoBoxes+`<script>a.addEventListener("pointerdown",function(e){
log([e.pointerId>1,e.isPrimary,e.width,e.height,e.pressure,e.button,e.buttons,e.clientX,e.clientY].join())});
a.addEventListener("touchstart",function(e){var t=e.touches[0];log([t.identifier>1,t.clientX,t.clientY,t.pageX,t.radiusX,t.force,t.touchType,t.target.id,e.touches.item(0)===t,e instanceof TouchEvent,t instanceof Touch].join())});
b.addEventListener("pointerdown",function(e){log("b:"+e.isPrimary)});</script>`)
	tp.touch(tev(platform.TouchStart, 0, tpt(3, 50, 40)), false)
	tp.touch(tev(platform.TouchStart, 1, tpt(3, 50, 40), tpt(4, 250, 40)), false)
	wantJS(t, tp, "L.join('|')", `"true,true,20,20,1,0,1,50,40|true,50,40,50,10,1,direct,a,true,true,true|b:false"`)
}

func TestTouchPreventDefault(t *testing.T) {
	tp := loadTouchPage(t, twoBoxes+`<script>a.addEventListener("touchstart",function(e){e.preventDefault()});
document.addEventListener("touchstart",function(e){e.preventDefault()}); /* passive by default: no effect */
document.addEventListener("click",function(e){log("click:"+e.target.id)});</script>`)
	if a := tp.touch(tev(platform.TouchStart, 0, tpt(0, 50, 50)), false); !a.Prevented {
		t.Error("touchstart on a: not prevented")
	}
	tp.touch(tev(platform.TouchEnd, 0, tpt(0, 50, 50)), false)
	tp.Tap(50, 50, 0)
	if a := tp.touch(tev(platform.TouchStart, 0, tpt(0, 250, 50)), false); a.Prevented {
		t.Error("touchstart on b prevented by a passive listener")
	}
	tp.touch(tev(platform.TouchEnd, 0, tpt(0, 250, 50)), false)
	tp.Tap(250, 50, 0)
	wantJS(t, tp, "L.join()", `"click:b"`)
}

func TestTouchEndPreventedNoClick(t *testing.T) {
	tp := loadTouchPage(t, twoBoxes+`<script>a.addEventListener("touchend",function(e){e.preventDefault()});
document.addEventListener("click",function(e){log("click:"+e.target.id)});</script>`)
	tp.touch(tev(platform.TouchStart, 0, tpt(0, 50, 50)), false)
	if a := tp.touch(tev(platform.TouchEnd, 0, tpt(0, 50, 50)), false); !a.Prevented {
		t.Error("touchend not prevented")
	}
	tp.Tap(50, 50, 0)
	wantJS(t, tp, "L.length", `0`)
}

func TestTouchPointerdownPreventedCompat(t *testing.T) {
	tp := loadTouchPage(t, twoBoxes+`<script>a.addEventListener("pointerdown",function(e){e.preventDefault()});
["mousedown","mouseup","click"].forEach(function(t){document.addEventListener(t,function(e){log(t)})});</script>`)
	tp.touch(tev(platform.TouchStart, 0, tpt(0, 50, 50)), false)
	tp.touch(tev(platform.TouchEnd, 0, tpt(0, 50, 50)), false)
	tp.Tap(50, 50, 0)
	wantJS(t, tp, "L.join()", `"click"`)
}

func TestTouchMovePreventedAndPanning(t *testing.T) {
	tp := loadTouchPage(t, twoBoxes+touchLogAll+`<script>a.addEventListener("touchmove",function(e){if(e.cancelable)e.preventDefault()},{passive:false})</script>`)
	tp.touch(tev(platform.TouchStart, 0, tpt(0, 50, 50)), false)
	if a := tp.touch(tev(platform.TouchMove, -1, tpt(0, 60, 50)), false); !a.Prevented {
		t.Error("touchmove not prevented")
	}
	// the browser pans: pointercancel, uncancelable touchmove, no pointerup
	if a := tp.touch(tev(platform.TouchMove, -1, tpt(0, 70, 50)), true); a.Prevented {
		t.Error("uncancelable touchmove reported prevented")
	}
	tp.touch(tev(platform.TouchMove, -1, tpt(0, 80, 50)), true)
	tp.touch(tev(platform.TouchEnd, 0, tpt(0, 80, 50)), true)
	wantJS(t, tp, "L.slice(7).join()", `"pointermove:a:touch,touchmove:a:111:true:a,`+
		`pointercancel:a:touch,lostpointercapture:a:touch,pointerout:a:touch,pointerleave:a:touch,pointerleave:BODY:touch,pointerleave:HTML:touch,touchmove:a:111:false:a,`+
		`touchmove:a:111:false:a,touchend:a:001:false:a"`)
}

func TestTouchCaptureRelease(t *testing.T) {
	tp := loadTouchPage(t, twoBoxes+`<script>a.addEventListener("pointerdown",function(e){log("has:"+a.hasPointerCapture(e.pointerId));a.releasePointerCapture(e.pointerId)});
["pointermove","pointerover","gotpointercapture"].forEach(function(t){document.addEventListener(t,function(e){log(t+":"+e.target.id)})});
document.addEventListener("touchmove",function(e){log("touchmove:"+e.target.id)});</script>`)
	tp.touch(tev(platform.TouchStart, 0, tpt(0, 50, 50)), false)
	tp.touch(tev(platform.TouchMove, -1, tpt(0, 250, 50)), false)
	// released: pointer events follow the finger; touch events keep the start target
	wantJS(t, tp, "L.join()", `"pointerover:a,has:true,pointerover:b,pointermove:b,touchmove:a"`)
}

func TestTouchSetPointerCaptureOther(t *testing.T) {
	tp := loadTouchPage(t, twoBoxes+`<script>a.addEventListener("pointerdown",function(e){b.setPointerCapture(e.pointerId)});
document.addEventListener("pointermove",function(e){log("pointermove:"+e.target.id)});
document.addEventListener("pointerup",function(e){log("pointerup:"+e.target.id)});</script>`)
	tp.touch(tev(platform.TouchStart, 0, tpt(0, 50, 50)), false)
	tp.touch(tev(platform.TouchMove, -1, tpt(0, 55, 50)), false)
	tp.touch(tev(platform.TouchEnd, 0, tpt(0, 55, 50)), false)
	wantJS(t, tp, "L.join()", `"pointermove:b,pointerup:b"`)
	wantJS(t, tp, `(function(){try{b.setPointerCapture(12345);return "ok"}catch(e){return e.name}})()`, `"NotFoundError"`)
}

func TestTouchAction(t *testing.T) {
	tp := loadTouchPage(t, `<div id=o style="touch-action:manipulation;position:absolute;left:0;top:0;width:300px;height:300px">
<div style="touch-action:pan-y;position:absolute;left:0;top:0;width:100px;height:100px"></div>
<div style="touch-action:none;position:absolute;left:200px;top:0;width:100px;height:100px"></div>
<div style="touch-action:pan-x pinch-zoom;position:absolute;left:0;top:200px;width:100px;height:100px"></div></div>`)
	for _, c := range []struct {
		x, y float64
		want TouchAllow
	}{{50, 50, TouchPanY}, {250, 50, 0}, {50, 250, TouchPanX | TouchZoom}, {150, 150, TouchPanX | TouchPanY | TouchZoom}, {500, 500, TouchAllowAll}} {
		a := tp.touch(tev(platform.TouchStart, 0, tpt(0, c.x, c.y)), false)
		tp.touch(tev(platform.TouchEnd, 0, tpt(0, c.x, c.y)), false)
		if a.Allow != c.want {
			t.Errorf("touch-action at %v,%v = %b, want %b", c.x, c.y, a.Allow, c.want)
		}
	}
}

func TestTouchFeatureDetection(t *testing.T) {
	tp := loadTouchPage(t, `<div id=d ontouchstart="log('attr')" style="width:100px;height:100px"></div>`)
	wantJS(t, tp, `['ontouchstart' in window,'ontouchend' in document,'ontouchmove' in document.body,navigator.maxTouchPoints,matchMedia('(pointer: coarse)').matches,matchMedia('(hover: none)').matches,matchMedia('(any-pointer: fine)').matches]`,
		`[true,true,true,5,true,true,false]`)
	tp.touch(tev(platform.TouchStart, 0, tpt(0, 50, 50)), false)
	wantJS(t, tp, "L.join()", `"attr"`)

	s := newServer(t, map[string]string{"/p": `<!doctype html><body>x</body>`})
	dp := newWebPage(t)
	dp.load(s.URL + "/p")
	wantJS(t, dp, `['ontouchstart' in window,navigator.maxTouchPoints,matchMedia('(pointer: coarse)').matches,matchMedia('(hover: hover)').matches,typeof TouchEvent]`,
		`[false,0,false,true,"function"]`)
}

func TestTouchEventConstructor(t *testing.T) {
	tp := loadTouchPage(t, `<div id=d></div>`)
	wantJS(t, tp, `(function(){var t=new Touch({identifier:7,target:d,clientX:3,force:0.5});
var e=new TouchEvent("touchstart",{touches:[t],changedTouches:[t],ctrlKey:true,bubbles:true});
var r=[t.identifier,t.clientX,t.force,t.target===d,e.touches.length,e.targetTouches.length,e.changedTouches[0]===t,e.ctrlKey,e.bubbles,e.touches===e.touches];
try{new Touch({identifier:1})}catch(x){r.push(x.name)}
try{new TouchEvent("x",{touches:[1]})}catch(x){r.push(x.name)}
return r})()`, `[7,3,0.5,true,1,0,true,true,true,true,"TypeError","TypeError"]`)
}

func TestTouchScrollNoWheel(t *testing.T) {
	tp := loadTouchPage(t, `<div style="height:3000px">tall</div>
<div id=box style="position:absolute;left:0;top:0;width:200px;height:200px;overflow:auto"><div style="height:1000px"></div></div>
<script>addEventListener("wheel",function(){log("wheel")});</script>`)
	tp.TouchScroll(400, 300, 0, 120) // outside the box: the viewport
	tp.waitFor("viewport scroll", func(d *Doc) bool { _, y := d.Scroll(); return y == 120 })
	tp.TouchScroll(50, 50, 0, 80) // over the box: the box
	wantJSSoon(t, tp, "[box.scrollTop,Math.round(scrollY),L.length]", `[80,120,0]`)
}

func TestTouchLongPressContextMenu(t *testing.T) {
	menus := make(chan ContextMenu, 4)
	s := newServer(t, map[string]string{"/p": `<!doctype html><html><head><script>window.L=[];function log(s){L.push(String(s))}</script></head><body style="margin:0">
<a id=l href="/x" style="display:block;width:100px;height:100px">link</a>
<div id=n style="width:100px;height:100px"></div>
<script>document.addEventListener("contextmenu",function(e){log(e.target.id+":"+e.isTrusted);if(e.target.id=="n")e.preventDefault()})</script></body></html>`})
	tp := newWebPage(t, func(c *Config) {
		c.MaxTouchPoints = 5
		c.OnContextMenu = func(m ContextMenu) { menus <- m }
	})
	tp.load(s.URL + "/p")
	tp.touch(tev(platform.TouchStart, 0, tpt(0, 50, 50)), false)
	if ok := <-tp.LongPress(50, 50, 0); !ok {
		t.Error("long press on the link: no menu")
	}
	select {
	case m := <-menus:
		if m.LinkURL == "" {
			t.Errorf("menu without the link: %+v", m)
		}
	case <-time.After(testTimeout):
		t.Fatal("no context menu")
	}
	tp.touch(tev(platform.TouchEnd, 0, tpt(0, 50, 50)), false)
	tp.touch(tev(platform.TouchStart, 0, tpt(0, 50, 150)), false)
	if ok := <-tp.LongPress(50, 150, 0); ok {
		t.Error("cancelled contextmenu opened the menu")
	}
	wantJS(t, tp, "L.join()", `"l:true,n:true"`)
}

func TestTouchCancel(t *testing.T) {
	tp := loadTouchPage(t, twoBoxes+touchLogAll)
	tp.touch(tev(platform.TouchStart, 0, tpt(0, 50, 50)), false)
	tp.touch(tev(platform.TouchStart, 1, tpt(0, 50, 50), tpt(1, 250, 50)), false)
	tp.touch(tev(platform.TouchCancel, -1, tpt(0, 50, 50), tpt(1, 250, 50)), false)
	tp.Tap(50, 50, 0) // cancelled: no tap
	wantJS(t, tp, "L.filter(function(s){return /cancel/.test(s)}).join()",
		`"pointercancel:a:touch,pointercancel:b:touch,touchcancel:a:001:false:a,touchcancel:b:001:false:b"`)
	wantJS(t, tp, "L.filter(function(s){return /click/.test(s)}).length", `0`)
}

// TestTouchRandomNoPanic feeds random, inconsistent touch input (lost
// ends, unknown ids, huge and NaN coordinates, too many fingers).
func TestTouchRandomNoPanic(t *testing.T) {
	tp := loadTouchPage(t, twoBoxes+`<script>document.addEventListener("pointerdown",function(e){e.target.setPointerCapture(e.pointerId)});
document.addEventListener("touchmove",function(e){if(e.cancelable)e.preventDefault()},{passive:false});
a.addEventListener("pointermove",function(){a.remove();document.body.appendChild(a)})</script>`)
	r := rand.New(rand.NewSource(1))
	vals := []float64{0, 50, 250, -1e9, 1e9, 3e6}
	var last <-chan TouchAck
	for i := 0; i < 400; i++ {
		n := r.Intn(14)
		pts := make([]platform.TouchPoint, n)
		for j := range pts {
			pts[j] = platform.TouchPoint{ID: r.Intn(6), X: vals[r.Intn(len(vals))] + r.Float64()*10, Y: vals[r.Intn(len(vals))], Pressure: r.Float64() * 2, Radius: r.Float64() * 50}
		}
		if r.Intn(20) == 0 && n > 0 {
			pts[0].X = nan()
		}
		ev := platform.TouchEvent{Phase: platform.TouchPhase(r.Intn(5)), Changed: r.Intn(n+2) - 1, Points: pts}
		last = tp.SendTouch(ev, r.Intn(3) == 0)
		if r.Intn(10) == 0 {
			tp.Tap(r.Intn(400), r.Intn(300), 0)
		}
		if r.Intn(10) == 0 {
			tp.TouchScroll(r.Intn(400), r.Intn(300), r.Float64()*100-50, r.Float64()*100-50)
		}
	}
	select {
	case <-last:
	case <-time.After(testTimeout):
		t.Fatal("no ack")
	}
	tp.idle()
	var n int
	tp.do(func(d *Doc) { n = len(tp.tch.pts) })
	if n > platform.MaxTouchPoints {
		t.Errorf("%d touches tracked", n)
	}
}

func nan() float64 { var z float64; return z / z }

func TestTouchMoveCoalescing(t *testing.T) {
	tp := loadTouchPage(t, twoBoxes+`<script>a.addEventListener("touchmove",function(e){log(e.touches[0].clientX)})</script>`)
	tp.touch(tev(platform.TouchStart, 0, tpt(0, 10, 10)), false)
	block, busy := make(chan struct{}), make(chan struct{})
	// the loop is busy before the first move arrives
	tp.post("test", func() { close(busy); <-block })
	select {
	case <-busy:
	case <-time.After(testTimeout):
		close(block)
		t.Fatal("the loop did not run the blocking task")
	}
	var chans []<-chan TouchAck
	for x := 11; x <= 60; x++ {
		chans = append(chans, tp.SendTouch(tev(platform.TouchMove, -1, tpt(0, float64(x), 10)), false))
	}
	close(block)
	for _, c := range chans {
		select {
		case <-c:
		case <-time.After(testTimeout):
			t.Fatal("a coalesced move got no ack")
		}
	}
	wantJS(t, tp, "L.join()", `"60"`)
}
