package webapi_test

import (
	"testing"

	"browser/webapi/webapitest"
)

// Every interface that supports indexed properties has
// %Array.prototype.values% as its own @@iterator ({writable,
// configurable}, not enumerable), interfaces that inherit their indexed
// properties included; only value iterables (NodeList, DOMTokenList) have
// entries/keys/values/forEach of their own. As measured in Chromium 156.
func TestIndexedIteratorInterfaces(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><form id=f1><input name=a><input name=b><input type=radio name=r><input type=radio name=r></form>
		<select id=s1><option>x<option>y</select><video id=v></video>`)
	e.Run(`var I = n => { var C = globalThis[n]; if (!C) return n + ":missing"; var p = C.prototype, d = Object.getOwnPropertyDescriptor(p, Symbol.iterator);
			if (!d) return n + ":no-own";
			var own = ["entries", "keys", "values", "forEach"].filter(m => Object.prototype.hasOwnProperty.call(p, m));
			if (own.some(m => p[m] !== Array.prototype[m])) return n + ":own methods differ from Array's";
			return (d.value === Array.prototype.values && d.writable && !d.enumerable && d.configurable ? "" : n + ":bad descriptor") + (own.length ? n + "+" + own.length : ""); };`)
	expectAll(e,
		`["HTMLFormElement", "HTMLSelectElement", "CSSStyleDeclaration", "DOMStringList", "TextTrackList", "SourceBufferList",
			"TextTrackCueList", "HTMLOptionsCollection", "HTMLFormControlsCollection", "CSSKeyframesRule", "RadioNodeList",
			"HTMLCollection", "FileList", "NamedNodeMap", "HTMLAllCollection", "MediaList", "StyleSheetList", "CSSRuleList",
			"DOMRectList", "DataTransferItemList", "NodeList", "DOMTokenList"].map(I).filter(s => s).join()`,
		"NodeList+4,DOMTokenList+4",
		// pair iterables keep their own entries() as @@iterator
		`[URLSearchParams, Headers, FormData].every(C => C.prototype[Symbol.iterator] === C.prototype.entries && C.prototype.entries !== Array.prototype.entries)`, "true",
		// interfaces without indexed properties have none
		`[Node, Element, Event, Storage, History].some(C => Symbol.iterator in C.prototype)`, "false",
		// iteration works through the indexed getter and length
		`var f = document.getElementById("f1"), s = document.getElementById("s1"); [[...f].map(x => x.name).join(""), [...s].map(x => x.text).join(""), [...s.options].length, [...f.elements].length, [...f.elements.namedItem("r")].length].join()`,
		"abrr,xy,2,4,2",
		`var rn = f.elements.namedItem("r"); [rn instanceof RadioNodeList, rn.forEach === NodeList.prototype.forEach, rn.entries === Array.prototype.entries].join()`, "true,true,true",
		`var d = document.createElement("div"); d.style.cssText = "color: red; top: 1px"; [...d.style].join()`, "color,top",
		`var st = document.createElement("style"); st.textContent = "@keyframes k { from { top: 0 } to { top: 1px } }"; document.head.appendChild(st); var kr = st.sheet.cssRules[0]; [[...kr].length, kr.length, kr[0] === kr.cssRules[0], kr[1] instanceof CSSKeyframeRule, kr[2]].join()`,
		"2,2,true,true,",
		`var tt = document.getElementById("v").addTextTrack("subtitles"); tt.addCue(new VTTCue(0, 1, "a")); [[...tt.cues].length, tt.cues[0].text, [...document.getElementById("v").textTracks].length].join()`,
		"1,a,1",
	)
}
