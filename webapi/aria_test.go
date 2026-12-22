package webapi_test

import (
	"testing"
)

// The ARIAMixin property set matches Chromium (oracle js/aria-reflection).
const ariaPropList = "ariaActionsElements,ariaActiveDescendantElement,ariaAtomic,ariaAutoComplete,ariaBrailleLabel,ariaBrailleRoleDescription,ariaBusy,ariaChecked,ariaColCount,ariaColIndex,ariaColIndexText,ariaColSpan,ariaControlsElements,ariaCurrent,ariaDescribedByElements,ariaDescription,ariaDetailsElements,ariaDisabled,ariaErrorMessageElements,ariaExpanded,ariaFlowToElements,ariaHasPopup,ariaHidden,ariaInvalid,ariaKeyShortcuts,ariaLabel,ariaLabelledByElements,ariaLevel,ariaLive,ariaModal,ariaMultiLine,ariaMultiSelectable,ariaNotify,ariaOrientation,ariaPlaceholder,ariaPosInSet,ariaPressed,ariaReadOnly,ariaRelevant,ariaRequired,ariaRoleDescription,ariaRowCount,ariaRowIndex,ariaRowIndexText,ariaRowSpan,ariaSelected,ariaSetSize,ariaSort,ariaValueMax,ariaValueMin,ariaValueNow,ariaValueText,role"

// WPT html/dom/aria-attribute-reflection, aria-element-reflection.
func TestARIAReflection(t *testing.T) {
	e := newEnv(t, `<div id=d></div><span id=sp></span><span id=sp2></span>`)
	T := func(src string) string {
		return `(() => { try { return String(` + src + `) } catch (e) { return 'threw:' + e.name } })()`
	}
	check(t, e,
		`Object.getOwnPropertyNames(Element.prototype).filter(n => /^aria|^role$/.test(n)).sort().join()`, ariaPropList,
		T(`(() => { const d = document.createElement('div'); d.ariaLabel = 'x'; const a = d.getAttribute('aria-label'); d.ariaLabel = null; return [a, d.hasAttribute('aria-label'), d.ariaLabel, d.role, (d.role = 'button', d.getAttribute('role'))] })()`), "x,false,,,button",
		T(`(() => { const d = document.createElement('div'); d.ariaChecked = undefined; return [d.getAttribute('aria-checked'), d.ariaChecked] })()`), ",",
		T(`(() => { const d = document.createElement('div'); d.setAttribute('aria-busy', 'TRUE'); return d.ariaBusy })()`), "TRUE",
		T(`(() => { const d = document.createElement('div'); d.ariaPosInSet = 3; d.ariaHasPopup = 'menu'; d.ariaBrailleRoleDescription = 'b'; d.ariaRowIndexText = 'r'; return [d.getAttribute('aria-posinset'), d.getAttribute('aria-haspopup'), d.getAttribute('aria-brailleroledescription'), d.getAttribute('aria-rowindextext')] })()`), "3,menu,b,r",
		T(`(() => { const d = document.createElement('div'); return [d.ariaActiveDescendantElement, d.ariaControlsElements, d.ariaLabelledByElements] })()`), ",,",
		T(`(() => { const d = document.getElementById('d'), e = document.getElementById('sp'); d.ariaActiveDescendantElement = e; const a = d.getAttribute('aria-activedescendant'); d.setAttribute('aria-labelledby', 'sp nope sp2'); const l = d.ariaLabelledByElements; const same = d.ariaLabelledByElements === l; d.ariaControlsElements = [e]; const c = d.getAttribute('aria-controls'); return [JSON.stringify(a), d.ariaActiveDescendantElement === e, l.length, l[0] === e, same, Object.isFrozen(l), JSON.stringify(c), d.ariaControlsElements.length] })()`), `"",true,2,true,true,true,"",1`,
		T(`(() => { const d = document.getElementById('d'), e = document.createElement('span'); d.ariaActiveDescendantElement = e; return [JSON.stringify(d.getAttribute('aria-activedescendant')), d.ariaActiveDescendantElement] })()`), `"",`,
		T(`(() => { const d = document.createElement('div'); d.ariaActiveDescendantElement = null; d.ariaControlsElements = null; return [d.hasAttribute('aria-activedescendant'), d.ariaActiveDescendantElement, d.hasAttribute('aria-controls'), d.ariaControlsElements] })()`), "false,,false,",
		T(`document.createElement('div').ariaControlsElements = [1]`), "threw:TypeError",
		T(`document.createElement('div').ariaActiveDescendantElement = 1`), "threw:TypeError",
		T(`typeof Element.prototype.ariaNotify + ':' + Element.prototype.ariaNotify.length + ':' + typeof Document.prototype.ariaNotify`), "function:1:function",
		T(`(() => { const d = document.createElement('div'), e = document.createElement('span'); document.body.append(d, e); d.ariaActiveDescendantElement = e; e.remove(); const r1 = d.ariaActiveDescendantElement; document.body.append(e); return [r1, d.ariaActiveDescendantElement === e] })()`), ",true",
		T(`(() => { const d = document.createElement('div'), e = document.createElement('span'); document.body.append(d, e); d.ariaControlsElements = [e]; const x = d.ariaControlsElements; const y = d.ariaControlsElements; d.ariaControlsElements = [e]; return [x === y, x === d.ariaControlsElements, JSON.stringify(d.getAttribute('aria-controls'))] })()`), `true,true,""`,
		// setting the content attribute clears the explicitly set element
		T(`(() => { const d = document.getElementById('d'), e = document.getElementById('sp'), f = document.createElement('i'); document.body.append(f); d.ariaActiveDescendantElement = f; d.setAttribute('aria-activedescendant', 'sp'); return d.ariaActiveDescendantElement === e })()`), "true",
		T(`(() => { const d = document.getElementById('d'), f = document.createElement('i'); document.body.append(f); d.ariaFlowToElements = [f]; d.setAttribute('aria-flowto', ''); return d.ariaFlowToElements.length })()`), "0",
		// shadow trees: elements in a shadow tree are not exposed to the host's light tree
		T(`(() => { const host = document.createElement('div'); document.body.append(host); const sr = host.attachShadow({mode: 'open'}); const inner = document.createElement('b'); sr.append(inner); const d = document.getElementById('d'); d.ariaActiveDescendantElement = inner; const out = d.ariaActiveDescendantElement; const x = document.createElement('u'); sr.append(x); x.ariaActiveDescendantElement = document.getElementById('sp'); return [out, x.ariaActiveDescendantElement === document.getElementById('sp')] })()`), ",true",
	)
	noErrors(t, e)
}

func TestARIAElementInternals(t *testing.T) {
	e := newEnv(t, `<span id=sp></span>`)
	e.Run(`
	  class X extends HTMLElement { constructor() { super(); this.i = this.attachInternals(); } }
	  customElements.define('x-aria', X);
	  var x = document.createElement('x-aria'); document.body.append(x);
	`)
	check(t, e,
		`Object.getOwnPropertyNames(ElementInternals.prototype).filter(n => /^aria|^role$/.test(n)).sort().join()`, "ariaActionsElements,ariaActiveDescendantElement,ariaAtomic,ariaAutoComplete,ariaBrailleLabel,ariaBrailleRoleDescription,ariaBusy,ariaChecked,ariaColCount,ariaColIndex,ariaColIndexText,ariaColSpan,ariaControlsElements,ariaCurrent,ariaDescribedByElements,ariaDescription,ariaDetailsElements,ariaDisabled,ariaErrorMessageElements,ariaExpanded,ariaFlowToElements,ariaHasPopup,ariaHidden,ariaInvalid,ariaKeyShortcuts,ariaLabel,ariaLabelledByElements,ariaLevel,ariaLive,ariaModal,ariaMultiLine,ariaMultiSelectable,ariaOrientation,ariaPlaceholder,ariaPosInSet,ariaPressed,ariaReadOnly,ariaRelevant,ariaRequired,ariaRoleDescription,ariaRowCount,ariaRowIndex,ariaRowIndexText,ariaRowSpan,ariaSelected,ariaSetSize,ariaSort,ariaValueMax,ariaValueMin,ariaValueNow,ariaValueText,role",
		`x.i.ariaBusy = 'true'; [x.i.ariaBusy, x.hasAttribute('aria-busy'), x.ariaBusy].join()`, "true,false,",
		`x.i.ariaRowSpan = null; String(x.i.ariaRowSpan)`, "null",
		`x.i.ariaControlsElements = [document.getElementById('sp')]; [x.i.ariaControlsElements.length, x.hasAttribute('aria-controls')].join()`, "1,false",
		`x.i.ariaActiveDescendantElement = document.getElementById('sp'); x.i.ariaActiveDescendantElement.id`, "sp",
	)
}
