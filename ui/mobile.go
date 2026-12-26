package ui

import (
	"fmt"
	"image"
	"net/url"
	"os"
	"sync"

	"browser/download"
	"browser/internal/androidenv"
	"browser/internal/gctune"
	"browser/internal/iosenv"
	"browser/platform"
)

// Mobile platform events (platform/android): the system Back button,
// the app's lifecycle and links handed over by other apps.

// handleBack runs the system Back button: it closes the topmost
// transient thing, else goes back in the tab's history, else sends the
// app to the background (Android keeps it running, as other browsers).
func (b *Browser) handleBack() {
	t := b.cur()
	switch {
	case b.popupOpen():
		b.closePopup()
	case b.fullscreen:
		b.setFullscreen(false)
	case b.addrFocus:
		b.blurAddress()
	case t != nil && t.back:
		b.userAction(t).Back()
	default:
		if bg, ok := b.win.(platform.Backgrounder); ok {
			bg.MoveToBack()
		}
	}
	b.dirtyCh = true
}

// handleLifecycle follows the app's visibility. Stopped: the system may
// kill the process without notice from now on, so the session and the
// profile are written at once, and the current page stops painting and
// animating until the app is visible again.
func (b *Browser) handleLifecycle(e platform.LifecycleEvent) {
	t := b.cur()
	switch e.State {
	case platform.LifecyclePaused:
		// On iOS, applicationWillResignActive precedes backgrounding:
		// save the session eagerly in case suspension follows quickly.
		if iosenv.Active() {
			b.saveSession(false)
		}
	case platform.LifecycleStopped:
		b.vlStopped = true
		b.syncVideoLayers()
		// Release camera and microphone when the app goes to background.
		for _, tb := range b.tabs {
			if tb.page != nil {
				tb.page.StopCapture()
			}
		}
		if t != nil {
			t.page.SetVisible(false)
		}
		b.saveSession(false)
		if b.prof != nil {
			if iosenv.Active() {
				// On iOS the kernel freezes the process shortly after
				// backgrounding: flush synchronously and drop transient
				// memory before suspension.
				b.prof.Flush()
				b.trimSharedCaches(false)
				gctune.ReleaseMemory()
			} else {
				go b.prof.Flush()
			}
		}
	case platform.LifecycleStarted:
		b.vlStopped = false
		if iosenv.Active() && b.prof != nil {
			// iOS silently reclaims TCP sockets while suspended.
			b.prof.NetworkState().CloseConnections()
		}
		if t != nil {
			t.page.SetVisible(!b.winHidden) // winstate.go
		}
		b.syncVideoLayers()
		b.dirtyCh, b.dirtyPg = true, true
	case platform.LifecycleResumed:
		if b.vlStopped {
			b.vlStopped = false
			if iosenv.Active() && b.prof != nil {
				b.prof.NetworkState().CloseConnections()
			}
			if t != nil {
				t.page.SetVisible(!b.winHidden)
			}
			b.syncVideoLayers()
			b.dirtyCh, b.dirtyPg = true, true
		}
	}
}

// handleOpenURL opens a link or shared text from another app in a new
// tab. The text is untrusted: only http and https URLs are opened as
// addresses; anything else becomes a search.
func (b *Browser) handleOpenURL(e platform.OpenURLEvent) {
	u := ""
	switch e.Kind {
	case platform.OpenURL:
		u = webURL(e.Text)
	case platform.OpenSearch:
		c := ClassifyInput(e.Text)
		if c.Kind == InputURL || c.Kind == InputAmbiguous {
			u = webURL(c.URL)
		}
		if u == "" {
			u = b.searchFor(e.Text)
		}
	}
	if u == "" {
		return
	}
	if t := b.newTab(u); t == nil { // the tab limit: use a regular tab if one exists
		t = b.cur()
		if t != nil && t.priv {
			for _, x := range b.tabs {
				if !x.priv {
					t = x
					break
				}
			}
		}
		if t != nil {
			b.navigateInput(t, u)
		}
	}
	b.dirtyCh = true
}

// webURL returns s if it is an absolute http or https URL, else "".
func webURL(s string) string {
	p, err := url.Parse(s)
	if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
		return ""
	}
	return p.String()
}

// hideTextInput hides a soft keyboard when no editable has the focus
// (platform.TextInputStater: Android).
// addrTextInputState describes the focused address bar to a soft
// keyboard (URL layout, Go key, the text around the caret for
// suggestions and autocorrect), when the window takes one. Offsets are
// UTF-16 units; an IME preedit sits at the caret as the composing region.
func (b *Browser) addrTextInputState(r image.Rectangle) bool {
	ts, ok := b.textInput.(platform.TextInputStater)
	if !ok {
		return false
	}
	b.clampAddrSel()
	kind := platform.TextInputURL
	if iosenv.Active() {
		kind = platform.TextInputSearch // the iOS URL keyboard has no space key
	}
	u16 := func(rs []rune) int { return utf16Len(string(rs)) }
	st := platform.TextInputState{
		Kind:       kind,
		Action:     platform.ActionGo,
		NoLearning: b.curPrivate(),
		Rect:       r,
		CompStart:  -1,
		CompEnd:    -1,
	}
	if b.preedit != "" {
		c := u16(b.addr[:b.caret])
		p := utf16Len(b.preedit)
		st.Text = string(b.addr[:b.caret]) + b.preedit + string(b.addr[b.caret:])
		st.SelStart, st.SelEnd = c+p, c+p
		st.CompStart, st.CompEnd = c, c+p
	} else {
		st.Text = string(b.addr)
		st.SelStart, st.SelEnd = u16(b.addr[:min(b.anchor, b.caret)]), u16(b.addr[:max(b.anchor, b.caret)])
	}
	if len(st.Text) > platform.MaxTextInputText {
		st.Text = "" // a huge typed URL: no surrounding text, offsets still right
		st.TextStart = st.SelStart
	}
	ts.SetTextInputState(st)
	return true
}

// utf16Len is the length of s in UTF-16 code units.
func utf16Len(s string) int {
	n := 0
	for _, c := range s {
		if c >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// mobileRestore: always restore the last session, silently. Android stops
// background apps at will (memory, updates, the phantom-process limit),
// so a session left "running" is the normal case there, not a crash; and
// users expect their tabs back, as in other mobile browsers.
func mobileRestore() bool { return androidenv.Active() || iosenv.Active() }

func (b *Browser) hideTextInput() {
	if ts, ok := b.textInput.(platform.TextInputStater); ok {
		ts.SetTextInputState(platform.TextInputState{Kind: platform.TextInputNone, CompStart: -1, CompEnd: -1})
	}
}

// publishDownloads copies each download that completes from now on into
// the system's shared Downloads collection, where the platform has one
// (Android: the browser's own files are private to the app, so without
// this the Files app and other apps would never see a download). The
// browser keeps its copy, which the downloads list opens. Called once per
// download manager.
var (
	hasSharedDownloads = platform.HasSharedDownloads
	publishDownloadFn  = platform.PublishDownload
)

func publishDownloads(m *download.Manager) (stop func()) {
	if m == nil || !hasSharedDownloads() {
		return func() {}
	}
	done := map[int64]bool{} // published or tried; only touched by the goroutine
	for _, it := range m.List() {
		if it.State == download.StateComplete {
			done[it.ID] = true // finished in an earlier run
		}
	}
	kick := make(chan struct{}, 1)
	quit := make(chan struct{})
	unsub := m.Subscribe(func() {
		select {
		case kick <- struct{}{}:
		default:
		}
	})
	go func() {
		for {
			select {
			case <-quit:
				return
			case <-kick:
			}
			for _, it := range m.List() {
				select {
				case <-quit:
					return
				default:
				}
				if it.State != download.StateComplete || done[it.ID] || it.Missing || it.Path == "" {
					continue
				}
				done[it.ID] = true
				if err := publishDownloadFn(it.Path, it.Name, it.MIME); err != nil {
					fmt.Fprintf(os.Stderr, "downloads: publishing %s: %v\n", it.Name, err)
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			unsub()
			close(quit)
		})
	}
}

// longPressKeyboard: a long press selected a word in a page field, and,
// as in Chrome, the soft keyboard opens. The backend opens it only for
// focus that follows a tap, so its tap window is restarted
// (TextInputGesturer) and the field described again; a description
// still on its way from the engine opens it too.
func (b *Browser) longPressKeyboard() {
	if g, ok := b.textInput.(platform.TextInputGesturer); ok {
		g.TextInputGesture()
		b.updateTextInputRect()
	}
}
