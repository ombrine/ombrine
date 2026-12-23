package webapi_test

import (
	"testing"

	"browser/webapi/webapitest"
)

func TestShadowRootAPI(t *testing.T) {
	e := newEnv(t, `<div id=host><span id=l slot=s>light</span>text</div><a id=a></a>`)
	check(t, e,
		`var host = document.getElementById('host'); var sr = host.attachShadow({mode:'open'}); sr instanceof ShadowRoot && sr instanceof DocumentFragment`, "true",
		`sr.mode + ' ' + (sr.host === host) + ' ' + (host.shadowRoot === sr) + ' ' + sr.delegatesFocus + ' ' + sr.slotAssignment + ' ' + sr.clonable + ' ' + sr.serializable`, "open true true false named false false",
		`(function(){ try { host.attachShadow({mode:'open'}) } catch (e) { return e.name } })()`, "NotSupportedError",
		`(function(){ try { document.getElementById('a').attachShadow({mode:'open'}) } catch (e) { return e.name } })()`, "NotSupportedError",
		`(function(){ try { document.createElement('div').attachShadow({}) } catch (e) { return e.constructor.name } })()`, "TypeError",
		`(function(){ try { document.createElement('div').attachShadow({mode:'x'}) } catch (e) { return e.constructor.name } })()`, "TypeError",
		`document.createElement('div').attachShadow({mode:'closed'}).mode + (function(){ var d = document.createElement('div'); d.attachShadow({mode:'closed'}); return d.shadowRoot })()`, "closednull",
		`sr.innerHTML = '<p id=p><slot name=s></slot></p><slot id=d></slot>'; sr.childNodes.length`, "2",
		`var p = sr.getElementById('p'); p.getRootNode() === sr && p.getRootNode({composed:true}) === document && p.isConnected`, "true",
		`sr.querySelector('slot[name=s]').assignedNodes()[0].id`, "l",
		`document.getElementById('l').assignedSlot === sr.querySelector('slot[name=s]')`, "true",
		`sr.getElementById('d').assignedNodes().length + ':' + host.lastChild.assignedSlot.id`, "1:d",
		`sr.getElementById('d').assignedElements().length`, "0",
		`document.querySelector('#p') === null && sr.querySelector('#p') === p`, "true",
		`sr.getHTML()`, `<p id="p"><slot name="s"></slot></p><slot id="d"></slot>`,
		`host.getHTML()`, `<span id="l" slot="s">light</span>text`,
		`(function(){ var h = document.createElement('div'); h.attachShadow({mode:'open', serializable:true}).innerHTML = '<b>x</b>'; return h.getHTML({serializableShadowRoots:true}) })()`, `<template shadowrootmode="open" shadowrootserializable=""><b>x</b></template>`,
		`(function(){ var h = document.createElement('div'); h.setHTMLUnsafe('<template shadowrootmode=open><i>s</i></template>z'); return h.shadowRoot.innerHTML + '|' + h.innerHTML })()`, `<i>s</i>|z`,
		`(function(){ var h = document.createElement('div'); h.innerHTML = '<template shadowrootmode=open><i>s</i></template>'; return String(h.shadowRoot) + h.firstChild.tagName })()`, `nullTEMPLATE`,
		`(function(){ var d = Document.parseHTMLUnsafe('<div id=x><template shadowrootmode=open>y</template></div>'); return d.getElementById('x').shadowRoot.textContent })()`, `y`,
		`(function(){ try { sr.cloneNode() } catch (e) { return e.name } })()`, "NotSupportedError",
		`host.cloneNode(true).shadowRoot`, "null",
		`(function(){ var h = document.createElement('div'); h.attachShadow({mode:'open', clonable:true}).innerHTML = '<b>c</b>'; return h.cloneNode(true).shadowRoot.innerHTML })()`, "<b>c</b>",
	)
	noErrors(t, e)
}

func TestShadowManualSlotsAndSlotChange(t *testing.T) {
	e := newEnv(t, `<div id=host><b id=x>x</b><b id=y>y</b></div>`)
	check(t, e,
		`var host = document.getElementById('host'); var sr = host.attachShadow({mode:'open', slotAssignment:'manual'}); sr.innerHTML = '<slot id=s></slot>'; var s = sr.getElementById('s'); s.assignedNodes().length`, "0",
		`s.assign(document.getElementById('y'), document.getElementById('x')); s.assignedNodes().map(n => n.id).join()`, "y,x",
		`(function(){ try { s.assign({}) } catch (e) { return e.constructor.name } })()`, "TypeError",
	)
	e.Run(`
		window.log = [];
		var h2 = document.createElement('div'); document.body.appendChild(h2);
		var r2 = h2.attachShadow({mode:'open'}); r2.innerHTML = '<slot id=t></slot>';
		r2.getElementById('t').addEventListener('slotchange', ev => log.push('slotchange:' + ev.target.id + ':' + ev.bubbles + ':' + ev.composed));
		h2.appendChild(document.createElement('i'));
		h2.appendChild(document.createElement('i'));
		log.push('sync');
		Promise.resolve().then(() => log.push('microtask'));
	`)
	e.W.PerformMicrotaskCheckpoint()
	e.Expect(`log.join(' ')`, "sync slotchange:t:true:false microtask")
	noErrors(t, e)
}

func TestShadowEventRetargetingJS(t *testing.T) {
	e := newEnv(t, `<div id=outer><div id=host></div></div>`)
	e.Run(`
		window.log = [];
		var host = document.getElementById('host');
		var sr = host.attachShadow({mode:'open'});
		sr.innerHTML = '<button id=btn>b</button>';
		var btn = sr.getElementById('btn');
		var nm = n => n === document ? 'doc' : n === window ? 'win' : n instanceof ShadowRoot ? 'shadow' : n.id;
		var l = ev => log.push(nm(ev.currentTarget) + ':' + nm(ev.target) + ':' + ev.composedPath().map(nm).join('/'));
		[btn, sr, host, document.getElementById('outer'), window].forEach(n => n.addEventListener('x', l));
		btn.dispatchEvent(new Event('x', {bubbles: true, composed: true}));
		window.composedLog = log.join(' ');
		log = [];
		btn.dispatchEvent(new Event('x', {bubbles: true}));
		window.plainLog = log.join(' ');
		log = [];
		var ev = new Event('x', {bubbles: true, composed: true});
		btn.dispatchEvent(ev);
		window.afterTarget = nm(ev.target) + ' ' + ev.composedPath().length;
		btn.addEventListener('click', ev => window.clickComposed = ev.composed);
		btn.click();
	`)
	e.Expect(`composedLog`, "btn:btn:btn/shadow/host/outer///doc/win shadow:btn:btn/shadow/host/outer///doc/win host:host:btn/shadow/host/outer///doc/win outer:host:btn/shadow/host/outer///doc/win win:host:btn/shadow/host/outer///doc/win")
	e.Expect(`plainLog`, "btn:btn:btn/shadow shadow:btn:btn/shadow")
	e.Expect(`afterTarget`, "host 0")
	e.Expect(`clickComposed`, "true")
	noErrors(t, e)
}

func TestShadowFocusDelegation(t *testing.T) {
	e := newEnv(t, `<div id=host></div>`)
	check(t, e,
		`var host = document.getElementById('host'); var sr = host.attachShadow({mode:'open', delegatesFocus:true}); sr.innerHTML = '<span>t</span><input id=i>'; host.focus(); document.activeElement === host`, "true",
		`sr.activeElement === sr.getElementById('i')`, "true",
		`host.matches(':focus')`, "true",
	)
	noErrors(t, e)
}

func TestCustomElementLifecycle(t *testing.T) {
	e := newEnv(t, `<x-early id=early a=1></x-early>`)
	e.Run(`
		window.log = [];
		class XEl extends HTMLElement {
			static get observedAttributes() { return ['a', 'b']; }
			constructor() { super(); log.push('ctor:' + (this.id || '?') + ':' + this.isConnected); }
			connectedCallback() { log.push('connected:' + this.id); }
			disconnectedCallback() { log.push('disconnected:' + this.id); }
			adoptedCallback(o, n) { log.push('adopted:' + this.id + ':' + (o !== n)); }
			attributeChangedCallback(name, oldV, newV, ns) { log.push('attr:' + this.id + ':' + name + ':' + oldV + '>' + newV); }
		}
		var early = document.getElementById('early');
		log.push('before-define:' + (early instanceof XEl) + ':' + early.matches(':defined'));
		customElements.define('x-early', XEl);
		log.push('after-define:' + (early instanceof XEl) + ':' + early.matches(':defined'));
	`)
	e.Expect(`log.join(' ')`, "before-define:false:false ctor:early:true attr:early:a:null>1 connected:early after-define:true:true")
	e.Run(`
		log = [];
		class YEl extends HTMLElement {
			static observedAttributes = ['k'];
			constructor() { super(); log.push('ctor'); }
			connectedCallback() { log.push('connected:' + this.id); }
			disconnectedCallback() { log.push('disconnected:' + this.id); }
			attributeChangedCallback(n, o, v) { log.push('attr:' + n + ':' + o + '>' + v); }
		}
		customElements.define('y-el', YEl);
		var y = document.createElement('y-el');
		log.push('created:' + (y instanceof YEl) + ':' + (y.constructor === YEl));
		y.id = 'y';
		y.setAttribute('k', '1');
		y.setAttribute('other', '1');
		y.setAttribute('k', '2');
		y.removeAttribute('k');
		document.body.appendChild(y);
		log.push('appended');
		y.remove();
		var n = new YEl();
		log.push('new:' + n.localName);
		document.body.innerHTML = '<y-el id=p k=v></y-el>';
		log.push('parsed:' + (document.body.firstChild instanceof YEl));
	`)
	e.Expect(`log.join(' ')`, "ctor created:true:true attr:k:null>1 attr:k:1>2 attr:k:2>null connected:y appended disconnected:y ctor new:y-el disconnected:early ctor attr:k:null>v connected:p parsed:true")
	check(t, e,
		`customElements.get('y-el') === YEl && customElements.getName(YEl)`, "y-el",
		`customElements.get('nope')`, "undefined",
		`(function(){ try { customElements.define('y-el', class extends HTMLElement {}) } catch (e) { return e.name } })()`, "NotSupportedError",
		`(function(){ try { customElements.define('nodash', class extends HTMLElement {}) } catch (e) { return e.name } })()`, "SyntaxError",
		`(function(){ try { customElements.define('z-el', YEl) } catch (e) { return e.name } })()`, "NotSupportedError",
		`(function(){ try { new HTMLElement() } catch (e) { return e.constructor.name } })()`, "TypeError",
		`(function(){ class Q extends HTMLElement {}; try { new Q() } catch (e) { return e.constructor.name } })()`, "TypeError",
	)
	noErrors(t, e)
}

func TestCustomElementUpgradeOrderAndWhenDefined(t *testing.T) {
	e := newEnv(t, `<z-a id=a1><z-a id=a2></z-a></z-a><div id=h></div>`)
	e.Run(`
		window.log = [];
		var h = document.getElementById('h');
		h.attachShadow({mode:'open'}).innerHTML = '<z-a id=inshadow></z-a>';
		var detached = document.createElement('z-a'); detached.id = 'detached';
		customElements.whenDefined('z-a').then(c => log.push('whenDefined:' + (c === ZA)));
		class ZA extends HTMLElement {
			constructor() { super(); log.push('ctor:' + this.id); }
			connectedCallback() { log.push('conn:' + this.id); }
		}
		customElements.define('z-a', ZA);
		log.push('defined');
		customElements.upgrade(detached);
		log.push('detached:' + (detached instanceof ZA));
	`)
	e.W.PerformMicrotaskCheckpoint()
	e.Expect(`log.join(' ')`, "ctor:a1 conn:a1 ctor:a2 conn:a2 ctor:inshadow conn:inshadow defined ctor:detached detached:true whenDefined:true")
	e.Expect(`customElements.whenDefined('z-a') instanceof Promise`, "true")
	noErrors(t, e)
}

func TestCustomElementFailedUpgrade(t *testing.T) {
	e := newEnv(t, `<f-el id=f></f-el>`)
	e.Run(`
		class F extends HTMLElement { constructor() { throw new Error('boom'); super(); } }
		customElements.define('f-el', F);
	`)
	check(t, e,
		`document.getElementById('f').matches(':defined')`, "false",
		`document.getElementById('f') instanceof F`, "false",
	)
	if len(e.Errors()) == 0 {
		t.Error("constructor exception should be reported")
	}
}

func TestCustomizedBuiltIn(t *testing.T) {
	e := newEnv(t, `<button is=fancy-button id=b>x</button>`)
	e.Run(`
		window.log = [];
		class FancyButton extends HTMLButtonElement {
			constructor() { super(); log.push('ctor:' + this.localName); }
			connectedCallback() { log.push('conn:' + this.id); }
		}
		customElements.define('fancy-button', FancyButton, {extends: 'button'});
		var c = document.createElement('button', {is: 'fancy-button'});
		log.push('created:' + (c instanceof FancyButton) + ':' + c.outerHTML);
		var n = new FancyButton();
		log.push('new:' + n.outerHTML);
	`)
	e.Expect(`log.join(' ')`, `ctor:button conn:b ctor:button created:true:<button is="fancy-button"></button> ctor:button new:<button is="fancy-button"></button>`)
	check(t, e,
		`document.getElementById('b') instanceof FancyButton`, "true",
		`(function(){ try { customElements.define('x-div', class extends HTMLElement {}, {extends: 'x-y'}) } catch (e) { return e.name } })()`, "NotSupportedError",
		`(function(){ class W extends HTMLDivElement {}; customElements.define('wrong-base', W, {extends: 'p'}); try { new W() } catch (e) { return e.constructor.name } })()`, "TypeError",
	)
	noErrors(t, e)
}

func TestCEReactionsOrder(t *testing.T) {
	// reactions run when the outermost [CEReactions] call returns, in
	// element-queue order, and inner calls drain their own queues
	e := newEnv(t, ``)
	e.Run(`
		window.log = [];
		class R extends HTMLElement {
			static observedAttributes = ['v'];
			connectedCallback() { log.push('conn:' + this.id); if (this.id === 'a') { this.setAttribute('v', 'x'); log.push('after-set'); } }
			attributeChangedCallback(n, o, v) { log.push('attr:' + this.id + ':' + v); }
		}
		customElements.define('r-el', R);
		var f = document.createDocumentFragment();
		var a = new R(); a.id = 'a';
		var b = new R(); b.id = 'b';
		f.append(a, b);
		document.body.append(f);
		log.push('end');
	`)
	e.Expect(`log.join(' ')`, "conn:a attr:a:x after-set conn:b end")
	noErrors(t, e)
}

func TestElementInternalsAndCustomStates(t *testing.T) {
	e := newEnv(t, `<form id=f><x-check name=agree></x-check><input name=n value=1></form>
		<style>x-check:state(on) { color: rgb(0, 128, 0); } x-check { color: rgb(255, 0, 0); }</style>`)
	e.Run(`
		class XCheck extends HTMLElement {
			static formAssociated = true;
			constructor() { super(); this.internals = this.attachInternals(); this.attachShadow({mode:'closed'}).innerHTML = '<span>box</span>'; }
			formAssociatedCallback(form) { window.assoc = form && form.id; }
			formResetCallback() { window.resetCalled = true; this.internals.states.delete('on'); }
			toggle() { var on = !this.internals.states.has('on'); on ? this.internals.states.add('on') : this.internals.states.delete('on'); this.internals.setFormValue(on ? 'yes' : null); }
		}
		customElements.define('x-check', XCheck);
	`)
	check(t, e,
		`var x = document.querySelector('x-check'); x.internals instanceof ElementInternals && x.internals.shadowRoot instanceof ShadowRoot`, "true",
		`assoc`, "f",
		`x.internals.form.id`, "f",
		`getComputedStyle(x).color`, "rgb(255, 0, 0)",
		`x.toggle(); x.matches(':state(on)') + ' ' + x.internals.states.has('on') + ' ' + x.internals.states.size`, "true true 1",
		`getComputedStyle(x).color`, "rgb(0, 128, 0)",
		`[...x.internals.states].join()`, "on",
		`Array.from(new FormData(document.getElementById('f')).entries()).map(e => e.join('=')).join('&')`, "agree=yes&n=1",
		`document.getElementById('f').reset(); resetCalled + ' ' + x.matches(':state(on)')`, "true false",
		`(function(){ try { x.attachInternals() } catch (e) { return e.name } })()`, "NotSupportedError",
		`(function(){ try { document.createElement('div').attachInternals() } catch (e) { return e.name } })()`, "NotSupportedError",
		`x.internals.setValidity({valueMissing: true}, 'required'); x.internals.validity.valid + ' ' + x.internals.validationMessage + ' ' + x.internals.checkValidity()`, "false required false",
	)
	noErrors(t, e)
}

func TestCustomElementDisabledShadow(t *testing.T) {
	e := newEnv(t, ``)
	check(t, e,
		`class NS extends HTMLElement { static disabledFeatures = ['shadow']; }; customElements.define('no-shadow', NS); (function(){ try { new NS().attachShadow({mode:'open'}) } catch (e) { return e.name } })()`, "NotSupportedError",
	)
	noErrors(t, e)
}

// TestLitLikeComponentLibrary exercises a small vanilla component library
// in the style of Lit: shadow styles via adoptedStyleSheets, templates,
// slots, reactive properties reflected to attributes, custom events that
// cross the shadow boundary.
func TestLitLikeComponentLibrary(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><html><body>
<todo-list id=list>
  <span slot=title>My tasks</span>
  <todo-item done>Write tests</todo-item>
  <todo-item>Ship shadow DOM</todo-item>
</todo-list>
<script>
const sheet = new CSSStyleSheet();
sheet.replaceSync(':host { display: block; border: 1px solid rgb(0, 0, 255); } :host([done]) .label { text-decoration: line-through; } ::slotted(*) { color: rgb(1, 2, 3); }');

class BaseElement extends HTMLElement {
  static properties = {};
  static get observedAttributes() { return Object.keys(this.properties); }
  constructor() {
    super();
    this.renderRoot = this.attachShadow({mode: 'open'});
    this.renderRoot.adoptedStyleSheets = [sheet];
    this._updateQueued = false;
    this.renders = 0;
  }
  attributeChangedCallback() { this.requestUpdate(); }
  connectedCallback() { this.requestUpdate(); }
  requestUpdate() {
    if (this._updateQueued) return;
    this._updateQueued = true;
    queueMicrotask(() => { this._updateQueued = false; this.renders++; this.renderRoot.innerHTML = this.render(); this.updated && this.updated(); });
  }
}

class TodoItem extends BaseElement {
  static properties = {done: Boolean};
  get done() { return this.hasAttribute('done'); }
  set done(v) { this.toggleAttribute('done', !!v); }
  render() { return '<input type=checkbox' + (this.done ? ' checked' : '') + '><span class=label part=label><slot></slot></span>'; }
  updated() {
    this.renderRoot.querySelector('input').onclick = () => {
      this.done = !this.done;
      this.dispatchEvent(new CustomEvent('todo-toggle', {bubbles: true, composed: true, detail: {done: this.done}}));
    };
  }
}

class TodoList extends BaseElement {
  render() {
    const items = [...this.querySelectorAll('todo-item')];
    const left = items.filter(i => !i.done).length;
    return '<h2><slot name=title></slot></h2><ul><slot></slot></ul><footer id=count>' + left + ' left</footer>';
  }
  connectedCallback() {
    super.connectedCallback();
    this.addEventListener('todo-toggle', () => this.requestUpdate());
  }
}
customElements.define('todo-item', TodoItem);
customElements.define('todo-list', TodoList);
</script>
</body></html>`, webapitest.Options{Scripts: true})
	e.W.PerformMicrotaskCheckpoint()
	check(t, e,
		`var list = document.getElementById('list'); list.shadowRoot.getElementById('count').textContent`, "1 left",
		`list.shadowRoot.querySelector('slot[name=title]').assignedNodes()[0].textContent`, "My tasks",
		`list.shadowRoot.querySelector('ul slot').assignedElements().length`, "2",
		`var items = document.querySelectorAll('todo-item'); items[0].done + ' ' + items[1].done`, "true false",
		`getComputedStyle(list).borderTopColor`, "rgb(0, 0, 255)",
		`getComputedStyle(list).display`, "block",
		`getComputedStyle(document.querySelector('[slot=title]')).color`, "rgb(1, 2, 3)",
		`var got = []; document.addEventListener('todo-toggle', e => got.push(e.target.localName + ':' + e.detail.done + ':' + e.composedPath().length)); items[1].shadowRoot.querySelector('input').click(); got.join()`, "todo-item:true:9",
	)
	e.W.PerformMicrotaskCheckpoint()
	check(t, e,
		`list.shadowRoot.getElementById('count').textContent`, "0 left",
		`items[1].hasAttribute('done')`, "true",
		`list.renders >= 2`, "true",
	)
	noErrors(t, e)
}

func TestShadowAndCERobustness(t *testing.T) {
	e := newEnv(t, ``)
	check(t, e,
		// nesting depth is capped
		`(function(){ var h = document.body, i = 0; try { for (; i < 1000; i++) { var d = document.createElement('div'); (h.shadowRoot || h).appendChild(d); d.attachShadow({mode:'open'}); h = d; } } catch (e) { return e.name + ' ' + (i > 100 && i < 200) } })()`, "NotSupportedError true",
		// a constructor that recursively creates itself hits the JS stack
		// limit; createElement reports the exception (no Go stack overflow)
		`(function(){ class Rec extends HTMLElement { constructor() { super(); document.createElement('rec-el'); } }; customElements.define('rec-el', Rec); try { return document.createElement('rec-el').localName } catch (e) { return 'threw' } })()`, "rec-el",
		// a connectedCallback that keeps re-inserting itself is bounded by the time limit only through JS; one level is fine
		`(function(){ var n = 0; class Bounce extends HTMLElement { connectedCallback() { if (++n < 50) { document.body.appendChild(this) } } }; customElements.define('bounce-el', Bounce); document.body.appendChild(new Bounce()); return n })()`, "50",
		// slots inside slots inside nested shadow trees
		`(function(){ var outer = document.createElement('div'); document.body.appendChild(outer); outer.innerHTML = '<span>leaf</span>'; var sr = outer.attachShadow({mode:'open'}); sr.innerHTML = '<div id=inner><slot></slot></div>'; var inner = sr.getElementById('inner'); inner.attachShadow({mode:'open'}).innerHTML = '<slot id=s2></slot>'; return inner.shadowRoot.getElementById('s2').assignedNodes({flatten:true}).map(n => n.textContent).join() })()`, "leaf",
	)
}

// Named-property setters of CSSStyleDeclaration and DOMStringMap are
// [CEReactions]: attributeChangedCallback runs before the assignment
// returns, with fresh old/new values. Queued until the next wrapped call,
// a Polymer-style "attribute -> this.style" mirror (YouTube's yt-icon)
// ping-ponged stale values forever.
func TestCEReactionsNamedSetters(t *testing.T) {
	e := newEnv(t, `<p></p>`)
	check(t, e,
		`var log = [], calls = 0; class M extends HTMLElement { static get observedAttributes() { return ['style', 'data-k'] } attributeChangedCallback(n, o, v) { calls++; log.push(n + ':' + o + '>' + v); if (calls < 50 && n === 'style' && o !== v) this.style = v } }; customElements.define('mirror-el', M); var el = document.createElement('mirror-el'); document.body.appendChild(el); el.setAttribute('style', 'color: red;'); calls = 0; log = []; el.style.opacity = '0.5'; calls`, "2",
		`log.join('|')`, "style:color: red;>color: red; opacity: 0.5;|style:color: red; opacity: 0.5;>color: red; opacity: 0.5;",
		`calls = 0; log = []; el.dataset.k = 'v'; var a = calls; delete el.dataset.k; a + ',' + calls + ',' + log.join('|')`, "1,2,data-k:null>v|data-k:v>null",
	)
}

// TestShadowStyleSheetCSSOM: a connected <style> in a shadow root has a
// CSSStyleSheet (consent managers build their UI in a closed shadow root
// with style.sheet.insertRule), owned by that element alone even when
// another element has the same text, listed in shadowRoot.styleSheets,
// and its inserted rules style the shadow tree only.
func TestShadowStyleSheetCSSOM(t *testing.T) {
	e := newEnv(t, `<div id=h1></div><div id=h2></div><p id=out class=x>doc</p>`)
	check(t, e,
		`var r1 = h1.attachShadow({mode:'closed'}), r2 = h2.attachShadow({mode:'open'});
		 r1.innerHTML = '<style></style><p class=x id=a>a</p>'; r2.innerHTML = '<style></style><p class=x id=b>b</p>';
		 var s1 = r1.querySelector('style'), s2 = r2.querySelector('style');
		 (s1.sheet instanceof CSSStyleSheet) + ' ' + (s1.sheet === s1.sheet) + ' ' + (s1.sheet !== s2.sheet) + ' ' + (s1.sheet.ownerNode === s1)`, "true true true true",
		`s1.sheet.insertRule('.x{color:rgb(1, 2, 3)}'); s1.sheet.cssRules.length + ' ' + s2.sheet.cssRules.length`, "1 0",
		`getComputedStyle(r1.getElementById('a')).color + ' ' + getComputedStyle(r2.getElementById('b')).color + ' ' + getComputedStyle(out).color`, "rgb(1, 2, 3) rgb(0, 0, 0) rgb(0, 0, 0)",
		`r1.styleSheets.length + ' ' + (r1.styleSheets[0] === s1.sheet) + ' ' + document.styleSheets.length`, "1 true 0",
		`var d = document.createElement('style'); var r3 = document.createElement('div').attachShadow({mode:'open'}); r3.appendChild(d); String(d.sheet)`, "null",
		`s2.media = 'print'; var keep = s2.sheet; s2.setAttribute('media', 'screen'); (keep === s2.sheet) + ' ' + s2.sheet.media.mediaText`, "true screen",
		`s1.textContent = '.x{color:rgb(4, 5, 6)}'; s1.sheet.cssRules.length + ' ' + getComputedStyle(r1.getElementById('a')).color`, "1 rgb(4, 5, 6)",
		`s1.remove(); String(s1.sheet) + ' ' + getComputedStyle(r1.getElementById('a')).color`, "null rgb(0, 0, 0)",
	)
	noErrors(t, e)
}
