package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
)

// The saved session as a whole: every window with its tabs, tab groups
// and geometry, the recently closed tabs (per window) and windows, and
// whether the browser was still running when the file was written (a
// file still marked running at the next start means the last session
// ended uncleanly: crash recovery).

// Session state limits.
const (
	MaxSessionWindows = 16 // the UI opens at most as many windows
	MaxClosedTabs     = 25 // recently closed tabs kept per window
	MaxClosedWindows  = 10 // recently closed windows kept
	// maxClosedTabsTotal bounds the tabs of all recently closed entries
	// (closed tabs and the tabs of closed windows).
	maxClosedTabsTotal = 250
	// maxSessionFile bounds the session file (written and read).
	maxSessionFile = 4 << 20
	maxWindowDim   = 1 << 14 // window width and height, UI px
	maxWindowPos   = 1 << 16 // |x|, |y| of a window position, device px
)

// SessionWindow is one window of a saved session.
type SessionWindow struct {
	Session
	// Width and Height are the window's content size in UI px (the page
	// area's width, the window height without the chrome: the units of
	// ui.Config.Width/Height); 0 when unknown.
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
	// X and Y are the screen position of the window's client area in
	// device px, when the window system reports it (HasPos).
	X      int  `json:"x,omitempty"`
	Y      int  `json:"y,omitempty"`
	HasPos bool `json:"hasPos,omitempty"`
	// Maximized: the window was maximized; Width, Height, X and Y are
	// then its normal (restored) bounds.
	Maximized bool `json:"maximized,omitempty"`
	// Display is the monitor the window was on, in the coordinates of X
	// and Y (zero when unknown).
	Display SessionRect `json:"display,omitzero"`
	// Closed are the window's recently closed tabs, newest first.
	Closed []ClosedTab `json:"closed,omitempty"`
}

// ClosedTab is a recently closed tab: the tab (with its back/forward
// entries), its position in the window and when it was closed (Unix ms).
type ClosedTab struct {
	SessionTab
	Pos      int   `json:"pos,omitempty"`
	ClosedAt int64 `json:"closedAt,omitempty"`
}

// ClosedWindow is a recently closed window (its own Closed list is not
// kept).
type ClosedWindow struct {
	SessionWindow
	ClosedAt int64 `json:"closedAt,omitempty"`
}

// SessionRect is a rectangle of the screen (a monitor's bounds).
type SessionRect struct {
	X int `json:"x,omitempty"`
	Y int `json:"y,omitempty"`
	W int `json:"w,omitempty"`
	H int `json:"h,omitempty"`
}

// WindowGeometry is a window's placement without its tabs: the fields of
// SessionWindow of the same names.
type WindowGeometry struct {
	Width     int         `json:"width,omitempty"`
	Height    int         `json:"height,omitempty"`
	X         int         `json:"x,omitempty"`
	Y         int         `json:"y,omitempty"`
	HasPos    bool        `json:"hasPos,omitempty"`
	Maximized bool        `json:"maximized,omitempty"`
	Display   SessionRect `json:"display,omitzero"`
}

// Geometry returns the placement fields of w.
func (w SessionWindow) Geometry() WindowGeometry {
	return WindowGeometry{Width: w.Width, Height: w.Height, X: w.X, Y: w.Y, HasPos: w.HasPos, Maximized: w.Maximized, Display: w.Display}
}

// SetGeometry sets the placement fields of w.
func (w *SessionWindow) SetGeometry(g WindowGeometry) {
	w.Width, w.Height, w.X, w.Y, w.HasPos, w.Maximized, w.Display = g.Width, g.Height, g.X, g.Y, g.HasPos, g.Maximized, g.Display
}

// SessionState is the saved state of the browser's windows.
type SessionState struct {
	Windows       []SessionWindow
	ClosedWindows []ClosedWindow // newest first
	// LastWindow is the placement of the window that last wrote the
	// session (kept when no window is left with tabs): a new window
	// opens with it when no session is restored, as in Chromium.
	LastWindow WindowGeometry
	// Running is true while the browser runs; a clean exit writes the
	// state with Running false.
	Running bool
}

// sessionFile is the file format: the first window's fields at the top
// level (the format of a one-window session), further windows in
// "windows".
type sessionFile struct {
	Version int `json:"version"`
	SessionWindow
	Windows       []SessionWindow `json:"windows,omitempty"`
	ClosedWindows []ClosedWindow  `json:"closedWindows,omitempty"`
	Running       bool            `json:"running,omitempty"`
	LastWindow    *WindowGeometry `json:"lastWindow,omitempty"`
}

func (p *Profile) sessionPath() string { return filepath.Join(p.dir, "session.json") }

// cleanWindow returns w cleaned; closedBud bounds its closed tabs.
func cleanWindow(w SessionWindow, bud, closedBud *sessionBudget) SessionWindow {
	out := SessionWindow{Session: cleanSessionB(w.Session, bud)}
	out.SetGeometry(cleanGeometry(w.Geometry()))
	if closedBud != nil {
		out.Closed = cleanClosedTabs(w.Closed, closedBud)
	}
	return out
}

// cleanGeometry drops out-of-range placement values: sizes up to
// maxWindowDim, positions and display corners within maxWindowPos.
func cleanGeometry(g WindowGeometry) WindowGeometry {
	var out WindowGeometry
	if g.Width > 0 && g.Height > 0 && g.Width <= maxWindowDim && g.Height <= maxWindowDim {
		out.Width, out.Height = g.Width, g.Height
	}
	if g.HasPos && absInt(g.X) <= maxWindowPos && absInt(g.Y) <= maxWindowPos {
		out.X, out.Y, out.HasPos = g.X, g.Y, true
	}
	out.Maximized = g.Maximized
	if d := g.Display; d.W > 0 && d.H > 0 && d.W <= maxWindowPos && d.H <= maxWindowPos && absInt(d.X) <= maxWindowPos && absInt(d.Y) <= maxWindowPos {
		out.Display = d
	}
	return out
}

func cleanClosedTabs(cs []ClosedTab, bud *sessionBudget) []ClosedTab {
	var out []ClosedTab
	for _, c := range cs {
		if len(out) >= MaxClosedTabs || bud.tabs <= 0 {
			break
		}
		st, ok := cleanSessionTab(c.SessionTab, 0, bud)
		if !ok {
			continue
		}
		st.Group = 0
		out = append(out, ClosedTab{SessionTab: st, Pos: max(0, min(c.Pos, MaxSessionTabs)), ClosedAt: max(0, c.ClosedAt)})
	}
	return out
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// cleanState bounds and filters st: at most MaxSessionWindows windows
// (windows left without tabs or closed tabs are dropped), tabs, bytes and closed entries
// within the budgets. scale (1, 2, 4, ...) divides the byte budgets.
func cleanState(st SessionState, scale int) SessionState {
	bud := newSessionBudget()
	closed := &sessionBudget{tabs: maxClosedTabsTotal, bytes: maxSessionBytes / 2, hist: maxSessionHistBytes / 2}
	for _, b := range []*sessionBudget{bud, closed} {
		b.bytes /= scale
		b.hist /= scale
	}
	out := SessionState{Running: st.Running, LastWindow: cleanGeometry(st.LastWindow)}
	for _, w := range st.Windows {
		if len(out.Windows) >= MaxSessionWindows {
			break
		}
		cw := cleanWindow(w, bud, closed)
		if len(cw.Tabs) > 0 || len(cw.Closed) > 0 {
			out.Windows = append(out.Windows, cw)
		}
	}
	for _, w := range st.ClosedWindows {
		if len(out.ClosedWindows) >= MaxClosedWindows {
			break
		}
		cw := cleanWindow(w.SessionWindow, closed, nil)
		if len(cw.Tabs) > 0 {
			out.ClosedWindows = append(out.ClosedWindows, ClosedWindow{SessionWindow: cw, ClosedAt: max(0, w.ClosedAt)})
		}
	}
	return out
}

var errSessionTooBig = errors.New("profile: session too large")

// encodeSessionState cleans and encodes st, halving the byte budgets
// until the file fits maxSessionFile (titles can grow when escaped).
func encodeSessionState(st SessionState) ([]byte, error) {
	for scale := 1; scale <= 64; scale *= 2 {
		c := cleanState(st, scale)
		f := sessionFile{Version: formatVersion, Running: c.Running, ClosedWindows: c.ClosedWindows}
		if c.LastWindow != (WindowGeometry{}) {
			lw := c.LastWindow
			f.LastWindow = &lw
		}
		if len(c.Windows) > 0 {
			f.SessionWindow = c.Windows[0]
			f.Windows = c.Windows[1:]
		}
		if f.Tabs == nil {
			f.Tabs = []SessionTab{}
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(f); err != nil {
			return nil, err
		}
		if buf.Len() <= maxSessionFile {
			return buf.Bytes(), nil
		}
	}
	return nil, errSessionTooBig
}

// decodeSessionState parses a session file (empty state if invalid).
func decodeSessionState(b []byte) SessionState {
	st, _ := decodeSessionStateOK(b)
	return st
}

// decodeSessionStateOK is decodeSessionState; ok is false when the file
// is not a session file of this version.
func decodeSessionStateOK(b []byte) (_ SessionState, ok bool) {
	var f sessionFile
	if len(b) > maxSessionFile {
		return SessionState{}, false
	}
	// a value of the wrong type (a window width of 1e400, a string)
	// leaves that field zero; the rest of the file still counts
	var te *json.UnmarshalTypeError
	if err := json.Unmarshal(b, &f); (err != nil && !errors.As(err, &te)) || f.Version != formatVersion {
		return SessionState{}, false
	}
	st := SessionState{Running: f.Running, ClosedWindows: f.ClosedWindows}
	if f.LastWindow != nil {
		st.LastWindow = *f.LastWindow
	}
	st.Windows = append(st.Windows, f.SessionWindow)
	if len(f.Windows) > MaxSessionWindows {
		f.Windows = f.Windows[:MaxSessionWindows]
	}
	st.Windows = append(st.Windows, f.Windows...)
	return cleanState(st, 1), true
}

// SaveSessionState records the windows, the recently closed tabs and
// windows, and the running mark (no-op in private profiles). A state
// without windows clears the saved session.
func (p *Profile) SaveSessionState(st SessionState) error {
	if p.dir == "" {
		return nil
	}
	b, err := encodeSessionState(st)
	if err != nil {
		return err
	}
	p.sessionMu.Lock()
	defer p.sessionMu.Unlock()
	if p.closed {
		return nil // nothing is written after Close
	}
	return writeFileAtomic(p.sessionPath(), b)
}

// LoadSessionState returns the saved state (empty if none, unreadable or
// in a private profile). A file of an older version without the running
// mark counts as a clean exit.
func (p *Profile) LoadSessionState() SessionState {
	if p.dir == "" {
		return SessionState{}
	}
	b, err := readFileLimited(p.sessionPath(), maxSessionFile)
	if errors.Is(err, errTooLarge) {
		keepAside(p.sessionPath(), nil, "too large") // the next save replaces it
	}
	if err != nil || b == nil {
		return SessionState{}
	}
	st, ok := decodeSessionStateOK(b)
	if !ok {
		// the next save replaces the file: keep the user's tabs
		keepAside(p.sessionPath(), b, "corrupt or unknown format")
	}
	return st
}
