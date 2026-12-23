package webapi_test

import (
	"testing"
	"time"
)

// Web Animations API tests (WPT-derived: web-animations/interfaces/*,
// timing-model/*, css-animations/getAnimations, css-transitions).

const waCatch = `(function(f){try{f();return 'none'}catch(e){return e.name}})`

func TestWAAPIInterfaces(t *testing.T) {
	e := newEnv(t, `<div id=d></div>`)
	check(t, e,
		`[typeof Animation, typeof KeyframeEffect, typeof AnimationEffect, typeof DocumentTimeline, typeof AnimationTimeline,
		  typeof AnimationPlaybackEvent, typeof CSSAnimation, typeof CSSTransition].join()`,
		"function,function,function,function,function,function,function,function",
		`Object.getPrototypeOf(Animation.prototype) === EventTarget.prototype`, "true",
		`Object.getPrototypeOf(KeyframeEffect.prototype) === AnimationEffect.prototype`, "true",
		`Object.getPrototypeOf(DocumentTimeline.prototype) === AnimationTimeline.prototype`, "true",
		`Object.getPrototypeOf(CSSAnimation.prototype) === Animation.prototype`, "true",
		`document.timeline instanceof DocumentTimeline && document.timeline === document.timeline`, "true",
		`typeof document.timeline.currentTime`, "number",
		waCatch+`(() => new AnimationEffect())`, "TypeError",
		waCatch+`(() => new AnimationTimeline())`, "TypeError",
		waCatch+`(() => new CSSAnimation())`, "TypeError",
		`var a = new Animation(); [a.playState, a.effect, a.timeline === document.timeline, a.startTime, a.currentTime, a.playbackRate, a.pending, a.replaceState, a.id === ''].join()`,
		"idle,,true,,,1,false,active,true",
		`new Animation(null, null).timeline`, "null",
		`a.ready instanceof Promise && a.ready === a.ready && a.finished instanceof Promise`, "true",
		waCatch+`(() => new Animation({}))`, "TypeError",
		waCatch+`(() => new Animation(null, {}))`, "TypeError",
		`var ev = new AnimationPlaybackEvent('finish', {currentTime: 5}); [ev.type, ev.currentTime, ev.timelineTime, ev.bubbles, ev instanceof Event].join()`,
		"finish,5,,false,true",
		`new AnimationPlaybackEvent('x').currentTime === null`, "true",
		waCatch+`(() => new AnimationPlaybackEvent('x', {currentTime: NaN}))`, "TypeError",
		`new DocumentTimeline({originTime: 100}).currentTime === document.timeline.currentTime - 100`, "true",
	)
	noErrors(t, e)
}

func TestWAAPIOldRedditPattern(t *testing.T) {
	// a=e.animate(...);a.addEventListener('cancel',...)
	e := newEnv(t, `<div id=d></div>`)
	check(t, e,
		`var d = document.getElementById('d'), log = [];
		 var a = d.animate([{opacity: 0}, {opacity: 1}], {duration: 100});
		 a.addEventListener('cancel', ev => log.push('cancel:' + ev.currentTime + ':' + (typeof ev.timelineTime)));
		 a.addEventListener('finish', ev => log.push('finish:' + ev.currentTime));
		 a instanceof Animation && a.effect instanceof KeyframeEffect && a.effect.target === d`, "true",
		`a.playState + ',' + a.pending + ',' + a.currentTime`, "running,true,0",
		`a.cancel(); a.playState + ',' + a.currentTime`, "idle,null",
	)
	e.Frame()
	check(t, e, `log.join()`, "cancel:null:number")
	noErrors(t, e)
}

func TestWAAPITimingModel(t *testing.T) {
	e := newEnv(t, `<div id=d></div>`)
	e.Run(`var d = document.getElementById('d'), log = [];
		var a = d.animate({opacity: [0, 1]}, {duration: 1000, fill: 'forwards'});
		a.ready.then(x => log.push('ready:' + (x === a) + ':' + a.playState + ':' + (a.startTime === document.timeline.currentTime)));
		a.finished.then(x => log.push('finished:' + (x === a)));
		a.onfinish = ev => log.push('onfinish:' + ev.currentTime + ':' + ev.timelineTime);`)
	e.Advance(10 * time.Millisecond)
	e.Frame()
	check(t, e,
		`log.join()`, "ready:true:running:true",
		`a.pending + ',' + a.currentTime`, "false,0",
	)
	start := e.String(`a.startTime`)
	e.Advance(500 * time.Millisecond)
	e.Frame()
	check(t, e,
		`a.currentTime`, "500",
		`a.startTime == `+start, "true",
		`a.effect.getComputedTiming().progress`, "0.5",
		`getComputedStyle(d).opacity`, "0.5",
		`a.playState`, "running",
	)
	e.Advance(600 * time.Millisecond)
	e.Frame()
	check(t, e,
		`a.playState + ',' + a.currentTime`, "finished,1000",
		`log.join('|')`, "ready:true:running:true|finished:true|onfinish:1000:"+e.String(`document.timeline.currentTime`),
		`getComputedStyle(d).opacity`, "1",
	)
	noErrors(t, e)
}

func TestWAAPIPausedComputedStyle(t *testing.T) {
	e := newEnv(t, `<div id=d style="width:100px"></div>`)
	check(t, e,
		`var d = document.getElementById('d');
		 var a = d.animate([{width: '0px', opacity: 0}, {width: '200px', opacity: 1}], 1000);
		 a.pause(); a.pending + ':' + (a.currentTime = 250) + ':' + a.playState + ',' + a.pending`, "true:250:paused,false",
		`getComputedStyle(d).width + ',' + getComputedStyle(d).opacity`, "50px,0.25",
		`a.currentTime = 750; getComputedStyle(d).width`, "150px",
		`a.cancel(); getComputedStyle(d).width + ',' + getComputedStyle(d).opacity`, "100px,1",
	)
	noErrors(t, e)
}

func TestWAAPIKeyframes(t *testing.T) {
	e := newEnv(t, `<div id=d></div>`)
	check(t, e,
		`var d = document.getElementById('d');
		 var kf = (x, o) => JSON.stringify(new KeyframeEffect(d, x, o).getKeyframes());
		 kf([{opacity: 0, backgroundColor: 'red', cssFloat: 'left', marginLeft: '5px'}, {opacity: 1, offset: 0.7, easing: 'steps(1, end)'}, {opacity: 0.5, composite: 'add'}])`,
		`[{"offset":null,"easing":"linear","composite":"auto","backgroundColor":"red","cssFloat":"left","marginLeft":"5px","opacity":"0","computedOffset":0},{"offset":0.7,"easing":"steps(1)","composite":"auto","opacity":"1","computedOffset":0.7},{"offset":null,"easing":"linear","composite":"add","opacity":"0.5","computedOffset":1}]`,
		`kf({opacity: [0, 1], color: 'red', offset: [0.2], easing: ['ease-in', 'step-start']})`,
		`[{"offset":0.2,"easing":"ease-in","composite":"auto","opacity":"0","computedOffset":0.2},{"offset":null,"easing":"steps(1, start)","composite":"auto","color":"red","opacity":"1","computedOffset":1}]`,
		`kf({opacity: 0.5})`, `[{"offset":null,"easing":"linear","composite":"auto","opacity":"0.5","computedOffset":1}]`,
		`kf({margin: ['1px', '2px']})`, `[{"offset":null,"easing":"linear","composite":"auto","margin":"1px","computedOffset":0},{"offset":null,"easing":"linear","composite":"auto","margin":"2px","computedOffset":1}]`,
		`kf({opacity: [1, 'foo', 0.5]})`, `[{"offset":null,"easing":"linear","composite":"auto","opacity":"1","computedOffset":0},{"offset":null,"easing":"linear","composite":"auto","computedOffset":0.5},{"offset":null,"easing":"linear","composite":"auto","opacity":"0.5","computedOffset":1}]`,
		`kf([{'--foo': '1', opacity: 0, 'background-color': 'red', float: 'left', transition: '1s', animationName: 'x', direction: 'rtl', display: 'none'}])`,
		`[{"offset":null,"easing":"linear","composite":"auto","--foo":"1","display":"none","opacity":"0","computedOffset":1}]`,
		`kf(null) + kf(undefined) + kf([])`, "[][][]",
		`kf([{opacity: 0}, {opacity: 0.5}, {opacity: 0.2}, {opacity: 1, offset: 0.9}, {opacity: 0}]).match(/"computedOffset":[0-9.]+/g).join()`,
		`"computedOffset":0,"computedOffset":0.3,"computedOffset":0.6,"computedOffset":0.9,"computedOffset":1`,
		waCatch+`(() => kf([{offset: 0.5}, {offset: 0.2}]))`, "TypeError",
		waCatch+`(() => kf([{offset: 1.5}]))`, "TypeError",
		waCatch+`(() => kf([{offset: NaN}]))`, "TypeError",
		waCatch+`(() => kf([{easing: 'bogus'}]))`, "TypeError",
		waCatch+`(() => kf([{easing: 'ease, linear'}]))`, "TypeError",
		waCatch+`(() => kf([{composite: 'bogus'}]))`, "TypeError",
		waCatch+`(() => kf([1, 2]))`, "TypeError",
		waCatch+`(() => kf({opacity: [0, 1], easing: ['linear', 'linear', 'bogus']}))`, "TypeError",
		waCatch+`(() => kf(5))`, "TypeError",
		waCatch+`(() => new KeyframeEffect(d))`, "TypeError",
		// custom iterator and getter order
		`var order = []; var it = {[Symbol.iterator]() { let i = 0; return {next() { return i < 2 ? {value: {opacity: i++}, done: false} : {done: true}; }}; }};
		 JSON.parse(kf(it)).map(k => k.opacity).join()`, "0,1",
		`var obj = {}; ['offset', 'easing', 'composite', 'opacity', 'left'].forEach(k => Object.defineProperty(obj, k, {get() { order.push(k); return k == 'easing' ? 'linear' : k == 'composite' ? 'auto' : k == 'offset' ? null : '1px'; }, enumerable: true}));
		 kf([obj]); order.join()`, "composite,easing,offset,left,opacity",
		// setKeyframes and copy constructor
		`var ef = new KeyframeEffect(d, {opacity: [0, 1]}, {duration: 100, delay: 5}); ef.setKeyframes({left: ['1px', '2px']}); ef.getKeyframes().map(k => k.left).join()`, "1px,2px",
		`var cp = new KeyframeEffect(ef); [cp.target === d, cp.getKeyframes().length, cp.getTiming().delay, cp === ef].join()`, "true,2,5,false",
		`ef.target = null; ef.target + ',' + ef.pseudoElement + ',' + ef.composite`, "null,null,replace",
		`ef.pseudoElement = ':before'; ef.pseudoElement`, "::before",
		waCatch+`(() => ef.pseudoElement = '::bogus')`, "SyntaxError",
		`ef.composite = 'add'; ef.composite = 'bogus'; ef.composite`, "add",
	)
	noErrors(t, e)
}

func TestWAAPITiming(t *testing.T) {
	e := newEnv(t, `<div id=d></div>`)
	check(t, e,
		`var d = document.getElementById('d');
		 var ef = new KeyframeEffect(null, null);
		 JSON.stringify(ef.getTiming())`,
		`{"delay":0,"direction":"normal","duration":"auto","easing":"linear","endDelay":0,"fill":"auto","iterationStart":0,"iterations":1}`,
		`JSON.stringify(ef.getComputedTiming())`,
		`{"delay":0,"direction":"normal","duration":0,"easing":"linear","endDelay":0,"fill":"none","iterationStart":0,"iterations":1,"activeDuration":0,"currentIteration":null,"endTime":0,"localTime":null,"progress":null}`,
		`ef.updateTiming({duration: 1000, iterations: Infinity, delay: 100, endDelay: -50, direction: 'alternate', fill: 'both', easing: 'ease-in-out', iterationStart: 0.5});
		 var ct = ef.getComputedTiming(); [ct.activeDuration, ct.endTime, ct.duration, ct.fill, ct.easing].join()`, "Infinity,Infinity,1000,both,ease-in-out",
		`new KeyframeEffect(null, null, 500).getTiming().duration`, "500",
		`new KeyframeEffect(null, null, {duration: 'auto'}).getTiming().duration`, "auto",
		`['linear(0, 0.5 50%, 1)', 'steps(3, end)', 'step-start', 'step-end', 'ease', 'cubic-bezier(0.42, 0, 1, 1)', 'steps(2, jump-none)', 'cubic-bezier(0.25, 0.1, 0.25, 1)'].map(x => new KeyframeEffect(null, null, {easing: x}).getTiming().easing).join('|')`,
		`linear(0 0%, 0.5 50%, 1 100%)|steps(3)|steps(1, start)|steps(1)|ease|cubic-bezier(0.42, 0, 1, 1)|steps(2, jump-none)|cubic-bezier(0.25, 0.1, 0.25, 1)`,
		waCatch+`(() => new KeyframeEffect(null, null, -1))`, "TypeError",
		waCatch+`(() => new KeyframeEffect(null, null, NaN))`, "TypeError",
		waCatch+`(() => new KeyframeEffect(null, null, {duration: 'abc'}))`, "TypeError",
		waCatch+`(() => new KeyframeEffect(null, null, {iterations: -1}))`, "TypeError",
		waCatch+`(() => new KeyframeEffect(null, null, {iterations: NaN}))`, "TypeError",
		waCatch+`(() => new KeyframeEffect(null, null, {iterationStart: -1}))`, "TypeError",
		waCatch+`(() => new KeyframeEffect(null, null, {delay: Infinity}))`, "TypeError",
		waCatch+`(() => new KeyframeEffect(null, null, {fill: 'bogus'}))`, "TypeError",
		waCatch+`(() => new KeyframeEffect(null, null, {direction: 'bogus'}))`, "TypeError",
		waCatch+`(() => new KeyframeEffect(null, null, {easing: 'initial'}))`, "TypeError",
		waCatch+`(() => new KeyframeEffect(null, null, {easing: 'var(--x)'}))`, "TypeError",
		waCatch+`(() => ef.updateTiming({duration: -5}))`, "TypeError",
		`ef.getTiming().duration`, "1000",
		`new KeyframeEffect(null, null, {duration: Infinity}).getComputedTiming().endTime`, "Infinity",
		// sampling at set current times (paused animation)
		`var a = new Animation(new KeyframeEffect(d, {opacity: [0, 1]}, {duration: 100, delay: 50, iterations: 3, direction: 'alternate', fill: 'both'}));
		 var at = t => { a.currentTime = t; var c = a.effect.getComputedTiming(); return [c.localTime, c.progress, c.currentIteration].join(':'); };
		 [at(0), at(50), at(75), at(150), at(175), at(275), at(350), at(1000)].join(' ')`,
		"0:0:0 50:0:0 75:0.25:0 150:1:1 175:0.75:1 275:0.25:2 350:1:2 1000:1:2",
		`a.effect.updateTiming({fill: 'none'}); [at(0), at(350)].join(' ')`, "0:: 350::",
		`a.effect.updateTiming({iterations: 2.5, direction: 'normal', delay: 0, fill: 'forwards'}); [at(250), at(260)].join(' ')`, "250:0.5:2 260:0.5:2",
		`a.effect.updateTiming({iterationStart: 0.5, iterations: 1}); at(0) + ' ' + at(50) + ' ' + at(100)`, "0:0.5:0 50:0:1 100:0.5:1",
		`a.effect.updateTiming({iterationStart: 0, easing: 'steps(2, start)', fill: 'both', delay: 10}); [at(0), at(10), at(30), at(60)].join(' ')`, "0:0:0 10:0.5:0 30:0.5:0 60:1:0",
		`a.effect.updateTiming({easing: 'linear', duration: 0, delay: 0, iterations: 2}); [at(-1), at(0)].join(' ')`, "-1:0:0 0:1:1",
		`a.effect.updateTiming({duration: 1e300, iterations: 1e300}); at(5)`, "5:5e-300:0",
	)
	noErrors(t, e)
}

func TestWAAPIPlaybackControl(t *testing.T) {
	e := newEnv(t, `<div id=d></div>`)
	e.Run(`var d = document.getElementById('d'), log = [];
		var a = d.animate({opacity: [0, 1]}, 1000);
		var r0 = a.ready;
		a.pause();
		var r1 = a.ready;`)
	check(t, e,
		`[r0 === r1, a.playState, a.pending, a.currentTime].join()`, "true,paused,true,0",
	)
	e.Advance(100 * time.Millisecond)
	e.Frame()
	check(t, e,
		`[a.playState, a.pending, a.currentTime, a.startTime].join()`, "paused,false,0,",
		`a.play(); var r2 = a.ready; [r2 !== r1, a.pending, a.playState].join()`, "true,true,running",
	)
	e.Advance(100 * time.Millisecond)
	e.Frame()
	e.Advance(400 * time.Millisecond)
	e.Frame()
	check(t, e,
		`a.currentTime`, "400",
		`a.playbackRate = 2; [a.currentTime, a.playbackRate].join()`, "400,2",
	)
	e.Advance(100 * time.Millisecond)
	e.Frame()
	check(t, e,
		`a.currentTime`, "600",
		`a.updatePlaybackRate(1); [a.playbackRate, a.pending].join()`, "2,true",
	)
	e.Advance(100 * time.Millisecond)
	e.Frame()
	check(t, e,
		`[a.playbackRate, a.pending, a.currentTime].join()`, "1,false,800",
		`a.reverse(); [a.playbackRate, a.pending, a.currentTime].join()`, "1,true,800",
	)
	e.Advance(100 * time.Millisecond)
	e.Frame()
	check(t, e,
		`[a.playbackRate, a.pending, a.currentTime].join()`, "-1,false,900",
	)
	e.Advance(200 * time.Millisecond)
	e.Frame()
	check(t, e,
		`a.currentTime`, "700",
		`a.finish(); [a.playState, a.currentTime].join()`, "finished,0",
		`a.playbackRate = 1; a.currentTime = 1500; [a.playState, a.currentTime].join()`, "finished,1500",
		`a.play(); [a.playState, a.currentTime, a.pending].join()`, "running,0,true",
		`a.startTime = document.timeline.currentTime - 250; [a.playState, a.pending, a.currentTime].join()`, "running,false,250",
		`a.startTime = null; [a.playState, a.currentTime].join()`, "paused,250",
		waCatch+`(() => a.currentTime = null)`, "TypeError",
		waCatch+`(() => a.playbackRate = NaN)`, "TypeError",
		`a.effect.updateTiming({iterations: Infinity}); a.playbackRate = -1; `+waCatch+`(() => a.finish())`, "none",
		`a.playbackRate = 1; `+waCatch+`(() => a.finish())`, "InvalidStateError",
		`a.playbackRate = 0; `+waCatch+`(() => a.finish())`, "InvalidStateError",
		`a.playbackRate = 1; a.cancel(); a.playbackRate = -1; `+waCatch+`(() => a.play())`, "InvalidStateError",
		`a.playbackRate = 1; `+waCatch+`(() => new Animation(null, null).reverse())`, "InvalidStateError",
		`var n = new Animation(null, null); n.play(); [n.playState, n.pending].join()`, "finished,true",
		`n.effect = new KeyframeEffect(null, null, 100); n.currentTime = 10; [n.playState, n.currentTime].join()`, "running,10",
	)
	noErrors(t, e)
}

func TestWAAPIPromisesAndEvents(t *testing.T) {
	e := newEnv(t, `<div id=d></div><div id=e></div>`)
	e.Run(`var d = document.getElementById('d'), log = [];
		var a = d.animate({opacity: [0, 1]}, 1000);
		var r = a.ready, f = a.finished;
		r.catch(err => log.push('ready:' + err.name));
		f.catch(err => log.push('finished:' + err.name));
		a.oncancel = ev => log.push('cancel:' + ev.currentTime + ':' + ev.isTrusted + ':' + Object.getPrototypeOf(ev).constructor.name);
		a.cancel();
		log.push('sync:' + (a.ready !== r) + ':' + (a.finished !== f) + ':' + a.playState);`)
	e.Run(`Promise.resolve().then(() => log.push('micro'))`)
	check(t, e, `log.join('|')`, "sync:true:true:idle|ready:AbortError|finished:AbortError|micro")
	e.Frame()
	check(t, e, `log.join('|')`, "sync:true:true:idle|ready:AbortError|finished:AbortError|micro|cancel:null:true:AnimationPlaybackEvent")
	if errs := e.Errors(); len(errs) > 0 {
		t.Errorf("unhandled rejections reported: %v", errs)
	}
	// cancel of an animation without pending task keeps the resolved ready promise
	e.Run(`log = [];
		var b = document.getElementById('e').animate(null, 100);`)
	e.Frame()
	check(t, e,
		`var rb = b.ready; b.cancel(); b.ready === rb`, "true",
	)
	// finish events of animations finishing in the same frame are sorted by finish time
	e.Run(`log = [];
		var x = d.animate(null, 300), y = d.animate(null, 100), z = d.animate(null, 200);
		[x, y, z].forEach((an, i) => { an.id = 'xyz'[i]; an.onfinish = () => log.push('finish:' + an.id); an.finished.then(() => log.push('promise:' + an.id)); });
		requestAnimationFrame(() => log.push('raf'));`)
	e.Frame()
	e.Advance(500 * time.Millisecond)
	e.Run(`requestAnimationFrame(() => log.push('raf2'))`)
	e.Frame()
	check(t, e, `log.join()`, "raf,promise:x,promise:y,promise:z,finish:y,finish:z,finish:x,raf2")
	// finish() notifies synchronously (promise resolved; event queued)
	e.Run(`log = []; var w = d.animate(null, 100); w.onfinish = () => log.push('ev'); w.finished.then(() => log.push('p')); w.finish(); log.push('sync:' + w.playState);`)
	check(t, e, `log.join()`, "sync:finished,p")
	e.Frame()
	check(t, e, `log.join()`, "sync:finished,p,ev")
	// a new finished promise once the animation leaves the finished state
	check(t, e, `var fp = w.finished; w.currentTime = 50; w.finished !== fp`, "true")
	noErrors(t, e)
}

func TestWAAPIReplace(t *testing.T) {
	e := newEnv(t, `<div id=d></div>`)
	e.Run(`var d = document.getElementById('d'), log = [];
		var a = d.animate({opacity: 0.5, left: '5px'}, {duration: 10, fill: 'forwards'});
		var b = d.animate({opacity: 0.2}, {duration: 10, fill: 'forwards'});
		var c = d.animate({left: '7px'}, {duration: 10, fill: 'forwards'});
		var p = d.animate({opacity: 0.3}, {duration: 10, fill: 'forwards'}); p.persist();
		var q = d.animate({opacity: 0.9}, {duration: 10, fill: 'forwards'});
		[a, b, c].forEach((x, i) => x.onremove = ev => log.push('remove:' + 'abc'[i] + ':' + ev.currentTime));`)
	e.Frame()
	e.Advance(50 * time.Millisecond)
	e.Frame()
	check(t, e,
		`[a.replaceState, b.replaceState, c.replaceState, p.replaceState, q.replaceState].join()`, "removed,removed,active,persisted,active",
		`log.join()`, "remove:a:10,remove:b:10",
		`getComputedStyle(d).opacity`, "0.9",
		`d.getAnimations().length`, "3",
		`a.persist(); [a.replaceState, d.getAnimations().length].join()`, "persisted,4",
	)
	noErrors(t, e)
}

func TestWAAPICommitStyles(t *testing.T) {
	e := newEnv(t, `<div id=d></div><span id=s style="display:none"></span>`)
	check(t, e,
		`var d = document.getElementById('d');
		 var a = d.animate({opacity: [0.2, 0.4], width: ['10px', '30px']}, {duration: 100, fill: 'forwards'});
		 a.finish(); a.commitStyles(); a.cancel(); [d.style.opacity, d.style.width, getComputedStyle(d).opacity].join()`, "0.4,30px,0.4",
		`var s = document.getElementById('s'); var b = s.animate({opacity: [0, 1]}, 100); `+waCatch+`(() => b.commitStyles())`, "InvalidStateError",
	)
	noErrors(t, e)
}

func TestWAAPIGetAnimations(t *testing.T) {
	e := newEnv(t, `<style>
		@keyframes spin { from { opacity: 0 } to { opacity: 1 } }
		@keyframes slide { to { margin-left: 100px } }
		.anim { animation: spin 2s linear infinite, slide 1s 0.5s both; }
		.tr { transition: opacity 1s 0.25s, margin-left 2s; }
	</style><div id=p><div id=c1></div><div id=c2></div></div>`)
	check(t, e,
		`var p = document.getElementById('p'), c1 = document.getElementById('c1'), c2 = document.getElementById('c2');
		 var s1 = c2.animate({width: ['0px', '10px']}, 1000), s2 = p.animate({opacity: [0, 1]}, 1000);
		 c1.className = 'anim';
		 var l = document.getAnimations(); l.map(x => Object.getPrototypeOf(x).constructor.name + ':' + (x.animationName || x.id || x.effect.target.id)).join()`,
		"CSSAnimation:spin,CSSAnimation:slide,Animation:c2,Animation:p",
		`var css = c1.getAnimations(); css[0] === document.getAnimations()[0] && css[0] === c1.getAnimations()[0]`, "true",
		`[css[0].playState, css[0].pending, css[0].effect.getTiming().duration, css[0].effect.getTiming().iterations, css[1].effect.getTiming().delay, css[1].effect.getTiming().fill].join()`,
		"running,true,2000,Infinity,500,both",
		`JSON.stringify(css[0].effect.getKeyframes().map(k => [k.offset, k.opacity, k.easing]))`, `[[0,"0","linear"],[1,"1","linear"]]`,
		`p.getAnimations().length + ',' + p.getAnimations({subtree: true}).length`, "1,4",
		`css[0].timeline === document.timeline && css[0] instanceof CSSAnimation`, "true",
	)
	e.Frame()
	e.Advance(300 * time.Millisecond)
	e.Frame()
	check(t, e,
		`[css[0].pending, css[0].currentTime, typeof css[0].startTime].join()`, "false,300,number",
		`css[0].startTime + 300 === document.timeline.currentTime`, "true",
		// transitions come first in composite order
		`c2.className = 'tr'; getComputedStyle(c2).opacity; c2.style.opacity = '0.5'; c2.style.marginLeft = '10px';
		 var l2 = c2.getAnimations(); l2.map(x => Object.getPrototypeOf(x).constructor.name + ':' + (x.transitionProperty || x.id)).join()`,
		"CSSTransition:margin-left,CSSTransition:opacity,Animation:",
		`var tr = l2[1]; [tr.effect.getTiming().delay, tr.effect.getTiming().duration, tr.effect.getTiming().easing, JSON.stringify(tr.effect.getKeyframes().map(k => k.opacity))].join()`,
		`250,1000,ease,["1","0.5"]`,
		// a running script animation of the property starts no transition
		// (Chromium, Firefox and WebKit; oracle js/waapi-transition-under-script)
		`var c3 = document.createElement('div'); p.appendChild(c3); c3.animate({opacity: [0, 1]}, 1000);
		 getComputedStyle(c3).opacity; c3.className = 'tr'; getComputedStyle(c3).opacity; c3.style.opacity = '0.5';
		 c3.getAnimations().map(x => Object.getPrototypeOf(x).constructor.name).join()`,
		"Animation",
	)
	e.Run(`c1.className = ''`)
	e.Frame()
	check(t, e,
		`[css[0].playState, c1.getAnimations().length].join()`, "idle,0",
	)
	noErrors(t, e)
}

func TestWAAPIRendering(t *testing.T) {
	e := newEnv(t, `<div id=d style="margin-left:0px"></div>`)
	e.Run(`var d = document.getElementById('d');
		var a = d.animate({marginLeft: ['0px', '100px']}, 1000);
		var b = d.animate({marginLeft: ['200px', '300px']}, {duration: 1000, delay: 500});`)
	check(t, e, `getComputedStyle(d).marginLeft`, "0px")
	e.Frame()
	e.Advance(250 * time.Millisecond)
	e.Frame()
	check(t, e, `getComputedStyle(d).marginLeft + ',' + d.getBoundingClientRect().left`, "25px,33")
	e.Advance(500 * time.Millisecond)
	e.Frame()
	check(t, e, `getComputedStyle(d).marginLeft`, "225px")
	e.Advance(1000 * time.Millisecond)
	e.Frame()
	check(t, e, `getComputedStyle(d).marginLeft + ',' + d.getAnimations().length`, "0px,0")
	if e.Anim == nil || e.Anim.Running() {
		t.Errorf("timeline should exist and be idle")
	}
	noErrors(t, e)
}

// A CSSAnimation starts pending and follows the CSS animation's clock.
func TestWAAPICSSAnimationClock(t *testing.T) {
	e := newEnv(t, `<style>
		@keyframes spin { from { opacity: 0 } to { opacity: 1 } }
		.anim { animation: spin 2s linear infinite; }
	</style><div id=p><div id=c1></div></div>`)
	e.Run(`var c1 = document.getElementById('c1'); c1.className = 'anim'; var css = c1.getAnimations();`)
	if got := e.String(`css.length + ':' + css[0].pending`); got != "1:true" {
		t.Errorf("before the first frame: %s, want 1:true", got)
	}
	e.Frame()
	if got := e.String(`css[0].pending + ':' + getComputedStyle(c1).opacity`); got != "false:0" {
		t.Errorf("first frame: %s, want false:0", got)
	}
	e.Advance(300 * time.Millisecond)
	e.Frame()
	if got := e.String(`css[0].pending + ':' + css[0].currentTime + ':' + getComputedStyle(c1).opacity + ':' + (c1.getAnimations()[0] === css[0])`); got != "false:300:0.15:true" {
		t.Errorf("after 300ms: %s, want false:300:0.15:true", got)
	}
}
