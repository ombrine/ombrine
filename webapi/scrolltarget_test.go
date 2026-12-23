package webapi_test

import "testing"

// The viewport's scroll event targets the Document (event.target and the
// capturing listener's currentTarget are document, never null) and
// bubbles to the window; visibilitychange likewise (dogfood: amazon's
// navigation bundle reads e.target.id in a document scroll listener).
func TestViewportScrollEventTargetsDocument(t *testing.T) {
	e := newEnv(t, `<div style="height:5000px"></div>`)
	check(t, e, `var R = []; document.addEventListener('scroll', function(e){ R.push('d:' + (e.target === document) + (e.currentTarget === document)) }, true);
		window.addEventListener('scroll', function(e){ R.push('w:' + (e.target === document) + (e.currentTarget === window) + e.bubbles) }); scrollTo(0, 100); R.length`, "0")
	e.RunTasks()
	check(t, e, `R.join()`, "d:truetrue,w:truetruetrue")
	noErrors(t, e)
}
