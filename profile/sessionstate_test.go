package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// Several windows, their geometry, groups, closed tabs and closed
// windows and the running mark survive a save/load.
func TestSessionStateRoundTrip(t *testing.T) {
	p, err := Open(Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	st := SessionState{
		Running: true,
		Windows: []SessionWindow{
			{Session: Session{Tabs: []SessionTab{{URL: "https://a.example/", Title: "A"}, {URL: "https://b.example/", Group: 1}}, Active: 1,
				Groups: []SessionGroup{{Title: "G", Color: "blue"}}},
				Width: 1000, Height: 700, X: 10, Y: -20, HasPos: true,
				Closed: []ClosedTab{{SessionTab: SessionTab{URL: "https://c.example/", Title: "C"}, Pos: 1, ClosedAt: 5}, {SessionTab: SessionTab{URL: "javascript:x"}}}},
			{Session: Session{Tabs: []SessionTab{{URL: "javascript:alert(1)"}}}},                           // nothing restorable: dropped
			{Session: Session{Tabs: []SessionTab{{URL: "https://d.example/"}}}, Width: 1 << 20, Height: 5}, // bad size: dropped
		},
		ClosedWindows: []ClosedWindow{{SessionWindow: SessionWindow{Session: Session{Tabs: []SessionTab{{URL: "https://e.example/"}}}, Width: 800, Height: 600}, ClosedAt: 9}},
	}
	if err := p.SaveSessionState(st); err != nil {
		t.Fatal(err)
	}
	got := p.LoadSessionState()
	if !got.Running || len(got.Windows) != 2 {
		t.Fatalf("state: %+v", got)
	}
	w := got.Windows[0]
	if len(w.Tabs) != 2 || w.Active != 1 || w.Tabs[1].Group != 1 || len(w.Groups) != 1 || w.Width != 1000 || w.Height != 700 || !w.HasPos || w.Y != -20 {
		t.Errorf("window 0: %+v", w)
	}
	if len(w.Closed) != 1 || w.Closed[0].URL != "https://c.example/" || w.Closed[0].Pos != 1 || w.Closed[0].ClosedAt != 5 {
		t.Errorf("closed tabs: %+v", w.Closed)
	}
	if w2 := got.Windows[1]; w2.Tabs[0].URL != "https://d.example/" || w2.Width != 0 || w2.Height != 0 {
		t.Errorf("window 1: %+v", w2)
	}
	if len(got.ClosedWindows) != 1 || got.ClosedWindows[0].Tabs[0].URL != "https://e.example/" || got.ClosedWindows[0].ClosedAt != 9 {
		t.Errorf("closed windows: %+v", got.ClosedWindows)
	}
	// the one-window API sees the first window
	if s := p.LoadSession(); len(s.Tabs) != 2 {
		t.Errorf("LoadSession: %+v", s)
	}
	// a clean exit clears the mark
	got.Running = false
	if err := p.SaveSessionState(got); err != nil {
		t.Fatal(err)
	}
	if p.LoadSessionState().Running {
		t.Error("running mark kept")
	}
}

// A session file of the one-window format (no running mark) still loads,
// as a clean exit.
func TestSessionStateOldFormat(t *testing.T) {
	dir := t.TempDir()
	p, err := Open(Options{Dir: dir, CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	old := fmt.Sprintf(`{"version":%d,"tabs":[{"url":"https://a.example/"},{"url":"https://b.example/"}],"active":1}`, formatVersion)
	if err := os.WriteFile(p.sessionPath(), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	st := p.LoadSessionState()
	if st.Running || len(st.Windows) != 1 || len(st.Windows[0].Tabs) != 2 || st.Windows[0].Active != 1 {
		t.Errorf("old file: %+v", st)
	}
}

// Everything is bounded: windows, tabs, closed entries, and the file
// stays under maxSessionFile even with titles that grow when escaped.
func TestSessionStateBounds(t *testing.T) {
	var st SessionState
	title := strings.Repeat("\x01", maxSessionTitle) // escaped as \u0001: 6 bytes each
	url := "https://x.example/" + strings.Repeat("a", maxSessionURL-40)
	for w := 0; w < 40; w++ {
		var sw SessionWindow
		for i := 0; i < 100; i++ {
			sw.Tabs = append(sw.Tabs, SessionTab{URL: url, Title: title})
			sw.Closed = append(sw.Closed, ClosedTab{SessionTab: SessionTab{URL: url, Title: title}})
		}
		st.Windows = append(st.Windows, sw)
		st.ClosedWindows = append(st.ClosedWindows, ClosedWindow{SessionWindow: sw})
	}
	b, err := encodeSessionState(st)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > maxSessionFile {
		t.Fatalf("file %d bytes", len(b))
	}
	got := decodeSessionState(b)
	tabs, closed := 0, 0
	for _, w := range got.Windows {
		tabs += len(w.Tabs)
		closed += len(w.Closed)
		if len(w.Closed) > MaxClosedTabs {
			t.Errorf("%d closed tabs in a window", len(w.Closed))
		}
	}
	for _, w := range got.ClosedWindows {
		closed += len(w.Tabs)
	}
	if len(got.Windows) == 0 || len(got.Windows) > MaxSessionWindows || tabs > MaxSessionTabs || closed > maxClosedTabsTotal || len(got.ClosedWindows) > MaxClosedWindows {
		t.Errorf("windows %d tabs %d closed %d closed windows %d", len(got.Windows), tabs, closed, len(got.ClosedWindows))
	}
}

// FuzzSessionState: any file decodes without panicking, and what it
// decodes to is stable across another save/load.
func FuzzSessionState(f *testing.F) {
	f.Add([]byte(fmt.Sprintf(`{"version":%d,"tabs":[{"url":"https://a.example/","group":1,"history":[{"url":"https://z.example/"},{"url":"https://a.example/"}],"index":1}],"groups":[{"color":"red"}],"closed":[{"url":"http://c/","pos":-3}],"windows":[{"tabs":[{"url":"about:blank"}],"width":5,"height":5,"hasPos":true,"x":-99999999}],"closedWindows":[{"tabs":[{"url":"file:///x"}]}],"running":true}`, formatVersion)))
	f.Add([]byte(`{"version":1,"windows":null}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		st := decodeSessionState(b)
		enc, err := encodeSessionState(st)
		if err != nil {
			t.Fatal(err)
		}
		st2 := decodeSessionState(enc)
		j1, _ := json.Marshal(st)
		j2, _ := json.Marshal(st2)
		if string(j1) != string(j2) {
			t.Fatalf("not stable:\n%s\n%s", j1, j2)
		}
	})
}

// Window placement (maximized, display, last window) survives a
// save/load; hostile values are dropped without losing the rest.
func TestSessionStatePlacement(t *testing.T) {
	p, err := Open(Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	disp := SessionRect{X: 1920, Y: 0, W: 2560, H: 1440}
	st := SessionState{
		Windows: []SessionWindow{{Session: Session{Tabs: []SessionTab{{URL: "https://a.example/"}}},
			Width: 900, Height: 600, X: 2000, Y: 40, HasPos: true, Maximized: true, Display: disp}},
		LastWindow: WindowGeometry{Width: 700, Height: 500, Maximized: true, Display: disp},
	}
	if err := p.SaveSessionState(st); err != nil {
		t.Fatal(err)
	}
	got := p.LoadSessionState()
	if len(got.Windows) != 1 || got.Windows[0].Geometry() != st.Windows[0].Geometry() {
		t.Fatalf("window: %+v", got.Windows)
	}
	if got.LastWindow != st.LastWindow {
		t.Errorf("last window: %+v", got.LastWindow)
	}
	// no window with tabs: the last window's placement is still kept
	if err := p.SaveSessionState(SessionState{LastWindow: st.LastWindow}); err != nil {
		t.Fatal(err)
	}
	if got := p.LoadSessionState(); got.LastWindow != st.LastWindow || len(got.Windows) != 0 {
		t.Errorf("last window alone: %+v", got)
	}
	// hostile values: wrong types, huge numbers, inverted display
	bad := fmt.Sprintf(`{"version":%d,"tabs":[{"url":"https://a.example/"}],"width":1e400,"height":"x","x":-99999999,"y":5,"hasPos":true,`+
		`"maximized":true,"display":{"x":0,"y":0,"w":-5,"h":100},"lastWindow":{"width":9999999,"height":600,"display":{"w":1e30}}}`, formatVersion)
	if err := os.WriteFile(p.sessionPath(), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	got = p.LoadSessionState()
	if len(got.Windows) != 1 || len(got.Windows[0].Tabs) != 1 {
		t.Fatalf("hostile file lost the tabs: %+v", got)
	}
	g := got.Windows[0].Geometry()
	if g.Width != 0 || g.Height != 0 || g.HasPos || g.Display != (SessionRect{}) || !g.Maximized {
		t.Errorf("hostile window geometry kept: %+v", g)
	}
	if got.LastWindow.Width != 0 || got.LastWindow.Display != (SessionRect{}) {
		t.Errorf("hostile last window kept: %+v", got.LastWindow)
	}
}
