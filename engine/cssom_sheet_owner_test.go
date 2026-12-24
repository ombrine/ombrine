package engine

import (
	"strings"
	"testing"
)

// sheetOwnerCheck is the page script of TestCSSOMSheetOwnerCrossOrigin.
// Every inline <style> carries data-tok, a class name only its own rules
// use; every cross-origin rule contains SECRET. It touches the sheets
// through the <style> elements first (or through document.styleSheets
// first with ?list), then through the links, and logs SO_BAD lines for
// any cross-origin rule read, any cross-origin access that is not a
// SecurityError, any inline sheet that is not its own element's, and any
// list entry whose owner does not give back the same sheet.
const sheetOwnerCheck = `<script>
var B = '{B}';
function rules(sh){ var r = sh.cssRules, o = []; for (var i = 0; i < r.length; i++) o.push(r[i].cssText); return o.join('|') }
function check(){
  var bad = [];
  function denied(what, f){
    try { var v = f(); bad.push(what + ':READ:' + v) }
    catch (e) { if (e.name !== 'SecurityError') bad.push(what + ':' + e.name) }
  }
  function foreign(what, sh){
    denied(what + '.cssRules', function(){ return rules(sh) });
    denied(what + '.rules', function(){ return sh.rules.length });
    denied(what + '.insertRule', function(){ return sh.insertRule('.x{}', 0) });
    denied(what + '.deleteRule', function(){ sh.deleteRule(0); return 'deleted' });
  }
  function sheet(what, sh){
    if (!sh) return;
    var on = sh.ownerNode;
    if (on && on.localName === 'style') {
      var t;
      try { t = rules(sh) } catch (e) { bad.push(what + ':INLINE_DENIED:' + e.name); return }
      var tok = on.getAttribute('data-tok');
      if (t.indexOf('SECRET') >= 0 || !tok || t.indexOf(tok) < 0) bad.push(what + ':NOT_ITS_OWN:' + t);
      var r = sh.cssRules;
      for (var i = 0; i < r.length; i++) if (r[i].styleSheet) imported(what + '/import' + i, r[i].styleSheet);
    } else if (on && on.localName === 'link') {
      if (sh.href.indexOf(B) === 0) { foreign(what, sh); return }
      var t;
      // a failed load (N, F: 404) has an empty origin-dirty sheet, as in Chromium
      try { t = rules(sh) } catch (e) { if (on.id !== 'N' && on.id !== 'F' || e.name !== 'SecurityError') bad.push(what + ':SAMEORIGIN_DENIED:' + e.name); return }
      if (t.indexOf('SECRET') >= 0) bad.push(what + ':LINK_READ:' + t);
      var r = sh.cssRules;
      for (var i = 0; i < r.length; i++) if (r[i].styleSheet) imported(what + '/import' + i, r[i].styleSheet);
    } else bad.push(what + ':OWNER:' + on);
  }
  function imported(what, sh){
    if (sh.href.indexOf(B) === 0) foreign(what, sh);
  }
  function styles(){
    var l = document.querySelectorAll('style');
    for (var i = 0; i < l.length; i++) {
      var st = l[i], t = st.getAttribute('type');
      if (t && t !== 'text/css') { if (st.sheet !== null) bad.push('style' + i + ':NONCSS_SHEET'); continue }
      if (!st.sheet) { bad.push('style' + i + ':NOSHEET'); continue }
      if (st.sheet.ownerNode !== st) bad.push('style' + i + ':OWNER');
      sheet('style#' + st.id, st.sheet);
    }
  }
  function list(){
    var l = document.styleSheets;
    for (var i = 0; i < l.length; i++) {
      var sh = l[i];
      if (!sh.ownerNode || sh.ownerNode.sheet !== sh) bad.push('list' + i + ':PAIRING');
      sheet('list' + i, sh);
    }
  }
  function links(){
    var l = document.querySelectorAll('link');
    for (var i = 0; i < l.length; i++) sheet('link#' + l[i].id, l[i].sheet);
  }
  if (location.search === '?list') { list(); styles() } else { styles(); list() }
  links();
  for (var i = 0; i < bad.length; i++) console.log('SO_BAD:' + bad[i]);
  console.log('SO_N:' + document.styleSheets.length);
}
window.addEventListener('load', function(){
  if (window.mutate) window.mutate();
  check();
  console.log('SO_DONE');
});
</script>`

// TestCSSOMSheetOwnerCrossOrigin: document.styleSheets and element.sheet
// must hand each sheet out with its own owner, whatever the mix of
// inline, fetched, failed, disabled and type-changed sheets; the rules of
// a cross-origin sheet (a <link> or an @import, also inside an inline
// sheet) are never readable or editable (SecurityError, as in Chromium).
// The positional pairing that preceded style.SheetOwners handed the
// cross-origin sheet out as the <style>'s in several of these layouts.
func TestCSSOMSheetOwnerCrossOrigin(t *testing.T) {
	sec := `<link id=X rel=stylesheet href="{B}/secret.css">`
	sec2 := `<link id=X2 rel=stylesheet href="{B}/secret2.css">`
	st := func(id string) string {
		return `<style id=` + id + ` data-tok=tok` + id + `>.tok` + id + `{color:green}</style>`
	}
	pages := map[string]string{
		"before":   sec + st("s1") + st("s2"),
		"after":    st("s1") + st("s2") + sec,
		"between":  st("s1") + sec + st("s2"),
		"mixed":    sec + st("s1") + sec2 + `<link id=L rel=stylesheet href="/same.css">` + st("s2") + sec,
		"disabled": `<link id=D rel=stylesheet disabled href="/disabled">` + st("s1") + sec,
		"base404":  `<base href="/nope.css"><link id=N rel=stylesheet href="/nope.css">` + st("s1") + sec,
		"typeflip": st("t") + sec + st("s1") + `<script>window.mutate = function(){ document.getElementById('t').setAttribute('type', 'text/plain'); getComputedStyle(document.body).color }</script>`,
		"import": st("s1") + `<style id=i data-tok=toki>@import url("{B}/secret.css"); .toki{color:blue}</style>` + sec +
			`<link id=LI rel=stylesheet href="/imp.css">` + st("s2"),
		"dynamic": sec + st("s1") + `<script>window.mutate = function(){
  var a = document.createElement('style'); a.id = 'd1'; a.setAttribute('data-tok', 'tokd1'); a.textContent = '.tokd1{color:red}';
  document.head.insertBefore(a, document.getElementById('X'));
  var b = document.createElement('link'); b.id = 'F'; b.rel = 'stylesheet'; b.href = '/missing.css'; document.head.insertBefore(b, a);
  document.getElementById('s1').remove();
}</script>`,
	}
	routes := map[string]reRoute{
		"B/secret.css":  {ct: "text/css", body: `.SECRET1 { color: red }`},
		"B/secret2.css": {ct: "text/css", body: `.SECRET2 { color: red }`},
		"A/same.css":    {ct: "text/css", body: `.same { color: blue }`},
		"A/imp.css":     {ct: "text/css", body: `@import url("{B}/secret2.css"); .imp { color: blue }`},
	}
	for name, head := range pages {
		routes["A/"+name] = reRoute{body: `<head>` + head + `</head><body>` + sheetOwnerCheck}
	}
	s := newReSites(t, routes)
	for name := range pages {
		for _, q := range []string{"", "?list"} {
			tp := newWebPage(t)
			tp.load(s.A.URL + "/" + name + q)
			if !reWait(tp, "SO_DONE") {
				t.Errorf("%s%s: no SO_DONE; logs: %v", name, q, tp.logs.get(""))
				continue
			}
			for _, l := range tp.logs.get("log SO_BAD") {
				t.Errorf("%s%s: %s", name, q, strings.TrimPrefix(l, "log "))
			}
		}
	}
}
