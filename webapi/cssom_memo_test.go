package webapi_test

import (
	"strings"
	"testing"

	"browser/webapi/webapitest"
)

// Two unrelated documents (different origins) in one process: element.style
// writes in one must not change how the other parses identical style text
// (it used to resolve against the writer's base URL, leaking it).
func TestInlineStyleMemoNoCrossOriginLeak(t *testing.T) {
	victim := webapitest.New(t, "<!doctype html><body><div id=d>x</div></body>", webapitest.Options{URL: "https://bank.example/account/12345/home"})
	victim.Run(`document.getElementById('d').style.backgroundImage = 'url("bg.png")'`)
	if got := victim.String(`getComputedStyle(document.getElementById('d')).backgroundImage`); !strings.Contains(got, "bg.png") {
		t.Errorf("victim's own style: %s", got)
	}

	attacker := webapitest.New(t, `<!doctype html><body><div id=p style='background-image: url("bg.png");'>x</div></body>`, webapitest.Options{URL: "https://evil.example/"})
	got := attacker.String(`getComputedStyle(document.getElementById('p')).backgroundImage`)
	if strings.Contains(got, "bank.example") || !strings.Contains(got, "bg.png") {
		t.Errorf("attacker reads %s: never the other document's base URL", got)
	}
}
