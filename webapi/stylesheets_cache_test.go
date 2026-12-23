package webapi_test

import (
	"testing"

	"browser/css"
)

// TestStyleSheetListCache: document.styleSheets is memoized
// (cssom.go documentSheets); every change of the sheet set must show.
func TestStyleSheetListCache(t *testing.T) {
	e := newEnv(t, `<style id=a>.a{}</style><link id=l rel=stylesheet href="l.css"><div id=d></div>`)
	check(t, e,
		`document.styleSheets.length`, "1",
		`var s2 = document.createElement('style'); s2.textContent = '.b{}'; document.body.appendChild(s2); document.styleSheets.length`, "2",
		`document.styleSheets[1] === s2.sheet && document.styleSheets.item(1) === s2.sheet`, "true",
		`s2.remove(); document.styleSheets.length + ',' + s2.sheet`, "1,null",
	)
	// a linked sheet arriving changes the list without any DOM mutation
	link := e.Doc.GetElementByID("l")
	ver := e.Doc.Version
	e.Res.SetLinkedSheet(link, css.ParseStylesheet(".l{}", link.ResolveURLAttr("href"), css.OriginAuthor))
	if e.Doc.Version != ver {
		t.Logf("note: SetLinkedSheet bumped Version")
	}
	check(t, e,
		`document.styleSheets.length`, "2",
		`document.styleSheets[1] === document.getElementById('l').sheet && document.styleSheets[1].ownerNode.id`, "l",
	)
	e.Res.SetLinkedSheet(link, nil)
	check(t, e, `document.styleSheets.length + ',' + document.getElementById('l').sheet`, "1,null")
}
