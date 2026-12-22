package webapi_test

import (
	"testing"
	"time"

	"browser/svg"
)

const smilDoc = `<svg id=s width=200 height=200>` +
	`<rect id=r x=0 y=0 width=10 height=10>` +
	`<animate id=a attributeName=x from=0 to=100 dur=2s begin=indefinite onend="log.push('onend-attr')"/>` +
	`</rect>` +
	`<circle id=c r=5><animate id=rep attributeName=r from=5 to=10 dur=1s begin=0s repeatCount=3 /></circle>` +
	`<animate id=other href="#c" attributeName=cx to=10 dur=indefinite/>` +
	`<mpath id=mp href="#r"/>` +
	`</svg>`

const smilCatch = `(function(f){try{f();return 'none'}catch(e){return e.name}})`

func TestSVGAnimationTimeline(t *testing.T) {
	e := newEnv(t, smilDoc)
	e.SMIL = svg.NewTimeline()
	e.SMILUpdate() // document time 0
	check(t, e,
		`var s = document.getElementById('s'), r = document.getElementById('r'), a = document.getElementById('a');
		 var rep = document.getElementById('rep'), other = document.getElementById('other');
		 var log = [];
		 a instanceof SVGAnimateElement && a instanceof SVGAnimationElement && a instanceof SVGElement`, "true",
		`[document.createElementNS('http://www.w3.org/2000/svg','set') instanceof SVGSetElement,
		  document.createElementNS('http://www.w3.org/2000/svg','animateTransform') instanceof SVGAnimateTransformElement,
		  document.createElementNS('http://www.w3.org/2000/svg','animateMotion') instanceof SVGAnimateMotionElement,
		  document.getElementById('mp') instanceof SVGMPathElement,
		  document.getElementById('mp') instanceof SVGAnimationElement].join()`, "true,true,true,true,false",
		`document.getElementById('mp').href.baseVal`, "#r",
		`a.targetElement === r && other.targetElement === document.getElementById('c')`, "true",
		`other.setAttribute('href', '#nope'); other.targetElement`, "null",
		smilCatch+`(() => a.getStartTime())`, "InvalidStateError",
		`a.getSimpleDuration()`, "2",
		smilCatch+`(() => other.getSimpleDuration())`, "NotSupportedError",
		`s.getCurrentTime() + ',' + a.getCurrentTime() + ',' + s.animationsPaused()`, "0,0,false",
		`a.addEventListener('beginEvent', ev => log.push(ev.type + ':' + ('initTimeEvent' in ev) + ':' + Object.getPrototypeOf(ev).constructor.name + ':' + ev.detail + ':' + (ev.view === window) + ':' + ev.bubbles + ':' + ev.isTrusted));
		 a.onbegin = () => log.push('onbegin');
		 rep.addEventListener('repeatEvent', ev => log.push('repeat:' + ev.detail));
		 typeof a.onend + ',' + (a.onbegin !== null)`, "function,true",
		`typeof TimeEvent`, "undefined",
		smilCatch+`(() => a.beginElementAt(NaN))`, "TypeError",
	)
	e.Run(`var saved0; a.addEventListener('beginEvent', ev => saved0 = ev, {once: true})`)
	renders := e.Renders
	e.Expect(`String(a.beginElement())`, "undefined")
	if e.Renders == renders {
		t.Errorf("beginElement did not request a render")
	}
	e.Advance(time.Second)
	e.SMILUpdate()
	check(t, e,
		`log.join('|')`, "beginEvent:true:TimeEvent:0:true:false:true|onbegin|repeat:1",
		smilCatch+`(() => new (Object.getPrototypeOf(saved0).constructor)('beginEvent'))`, "TypeError",
		`a.getStartTime() + ',' + s.getCurrentTime() + ',' + a.getCurrentTime()`, "0,1,1",
		`r.x.baseVal.value + ',' + r.x.animVal.value + ',' + r.x.animVal.valueAsString`, "0,50,50",
		smilCatch+`(() => { r.x.animVal.value = 3 })`, "NoModificationAllowedError",
		`s.pauseAnimations(); s.animationsPaused()`, "true",
	)
	e.Advance(time.Second)
	e.SMILUpdate()
	check(t, e,
		`s.getCurrentTime()`, "1",
		`s.setCurrentTime(1.5); s.getCurrentTime()`, "1.5",
	)
	e.SMILUpdate()
	check(t, e,
		`r.x.animVal.value`, "75",
		`s.unpauseAnimations(); s.animationsPaused()`, "false",
	)
	e.Advance(time.Second) // document time 2.5: a ended (fill=remove)
	e.SMILUpdate()
	check(t, e,
		`log.slice(3).sort().join('|')`, "onend-attr|repeat:2",
		`r.x.animVal.value + ',' + a.getStartTime() + ',' + s.getCurrentTime()`, "0,0,2.5",
		`var saved; a.addEventListener('endEvent', ev => saved = ev); a.beginElement(); a.endElementAt(0.5); 'ok'`, "ok",
	)
	e.Advance(time.Second)
	e.SMILUpdate()
	check(t, e,
		`saved instanceof Event && Object.getPrototypeOf(saved) === Object.getPrototypeOf(saved0)`, "true",
		`saved.initTimeEvent('x', null, 7); saved.type + ',' + saved.detail + ',' + saved.view`, "x,7,null",
		smilCatch+`(() => saved.initTimeEvent('x', {}, 7))`, "TypeError",
	)
	noErrors(t, e)
}

func TestSVGAnimationFallback(t *testing.T) {
	e := newEnv(t, smilDoc) // no host timeline
	check(t, e,
		`var s = document.getElementById('s'), a = document.getElementById('a'), r = document.getElementById('r');
		 String(a.beginElement()) + String(a.endElement()) + String(a.beginElementAt(1)) + String(a.endElementAt(1))`,
		"undefinedundefinedundefinedundefined",
		smilCatch+`(() => a.getStartTime())`, "InvalidStateError",
		`a.getSimpleDuration()`, "2",
		smilCatch+`(() => document.getElementById('other').getSimpleDuration())`, "NotSupportedError",
		`r.x.animVal.value`, "0",
		`s.animationsPaused()`, "false",
		`s.setCurrentTime(2); s.getCurrentTime() + ',' + a.getCurrentTime()`, "2,2",
		`s.pauseAnimations(); s.animationsPaused()`, "true",
	)
	e.Advance(time.Second)
	check(t, e,
		`s.getCurrentTime()`, "2",
		`s.setCurrentTime(-5); s.getCurrentTime()`, "0",
		`s.setCurrentTime(4); s.unpauseAnimations(); s.animationsPaused()`, "false",
		smilCatch+`(() => s.setCurrentTime(Infinity))`, "TypeError",
	)
	e.Advance(time.Second)
	check(t, e, `s.getCurrentTime()`, "5")
	noErrors(t, e)
}
