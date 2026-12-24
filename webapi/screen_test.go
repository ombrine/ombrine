package webapi_test

import (
	"testing"

	"browser/webapi"
	"browser/webapi/webapitest"
)

// screenHost adds webapi.ScreenHost to the test host.
type screenHost struct {
	*webapitest.Host
	si *webapi.ScreenInfo
}

func (h screenHost) ScreenInfo() (webapi.ScreenInfo, bool) {
	if h.si == nil {
		return webapi.ScreenInfo{}, false
	}
	return *h.si, true
}

func TestScreenFromHost(t *testing.T) {
	// 1920x1080 monitor at 150% with a 72 px bottom taskbar, window
	// 1296x816 px at 312,132 (CSS: 864x544 at 208,88)
	si := &webapi.ScreenInfo{Width: 1280, Height: 720, AvailWidth: 1280, AvailHeight: 672,
		HasFrame: true, OuterWidth: 864, OuterHeight: 544, ScreenX: 208, ScreenY: 88}
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{
		WrapHost: func(h *webapitest.Host) webapi.Host { return screenHost{Host: h, si: si} },
	})
	check(t, e,
		`[screen.width, screen.height, screen.availWidth, screen.availHeight, screen.availLeft, screen.availTop].join()`, "1280,720,1280,672,0,0",
		`[outerWidth, outerHeight, screenX, screenY, screenLeft, screenTop].join()`, "864,544,208,88,208,88",
		`innerWidth + 'x' + innerHeight`, "800x600",
		`matchMedia('(device-width: 1280px)').matches + ',' + matchMedia('(max-device-height: 700px)').matches`, "true,false",
		`screen.orientation.type`, "landscape-primary",
		`var changes = 0; screen.onchange = function(){ changes++ }; screen.addEventListener('change', function(){ changes += 10 }); changes`, "0",
	)
	// live: the window moved to a portrait monitor with a left taskbar
	*si = webapi.ScreenInfo{Width: 1080, Height: 1920, AvailLeft: 48, AvailWidth: 1032, AvailHeight: 1920,
		HasFrame: true, OuterWidth: 900, OuterHeight: 1200, ScreenX: 100, ScreenY: -8}
	e.W.ScreenChanged()
	check(t, e,
		`changes`, "11",
		`[screen.width, screen.height, screen.availWidth, screen.availHeight, screen.availLeft].join()`, "1080,1920,1032,1920,48",
		`[outerWidth, outerHeight, screenX, screenY].join()`, "900,1200,100,-8",
		`screen.orientation.type`, "portrait-primary",
		`matchMedia('(orientation: portrait)').matches + ',' + matchMedia('(device-aspect-ratio: 9/16)').matches`, "false,true",
	)
	// no change: no event
	e.W.ScreenChanged()
	check(t, e, `changes`, "11")
	noErrors(t, e)
}

func TestScreenDefaults(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{
		WrapHost: func(h *webapitest.Host) webapi.Host { return screenHost{Host: h} }, // knows nothing
	})
	check(t, e,
		`[screen.width, screen.height, screen.availWidth, screen.availHeight, screen.availLeft, screen.availTop].join()`, "1920,1080,1920,1080,0,0",
		`[outerWidth, outerHeight, screenX, screenY].join()`, "800,600,0,0",
		`matchMedia('(device-width: 1920px)').matches`, "true",
	)
	e2 := webapitest.New(t, `<!doctype html><body></body>`, webapitest.Options{Window: webapi.Options{ScreenWidth: 1366, ScreenHeight: 768}})
	check(t, e2, `screen.width + 'x' + screen.availHeight`, "1366x768")
}
