package engine

import "testing"

// A mobile viewport gives scroll containers overlay scrollbars, as Chrome
// for Android: an overflow-y: scroll menu panel keeps its full client
// width (BBC's navigation drawer showed classic scrollbars with arrows
// and a horizontal bar); desktop pages keep the classic gutters.
func TestMobileViewportOverlayScrollbars(t *testing.T) {
	page := `<!doctype html><meta name=viewport content="width=device-width"><style>body{margin:0}
#d{width:300px;height:200px;overflow-y:scroll}#d>p{height:1000px;margin:0}</style><div id=d><p></p></div>`
	s := newServer(t, map[string]string{"/p": page})
	for _, mobile := range []bool{true, false} {
		tp := mobilePage(t, mobile, nil)
		tp.load(s.URL + "/p")
		want := "300"
		if !mobile {
			want = "285" // (15px classic scrollbar)
		}
		wantJS(t, tp, `document.getElementById('d').clientWidth`, want)
	}
}
