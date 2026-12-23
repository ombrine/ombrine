package contentblock

import "time"

// The request log: each page (NewPage) remembers its latest requests as
// the blocker saw them, with the deciding rule and its list, so that a
// broken site can be debugged (the about:blocked page).

// Action is what the blocker did with a request.
type Action uint8

const (
	ActionAllowed       Action = iota // no rule matched
	ActionBlocked                     // a blocking rule matched
	ActionRedirected                  // blocked and answered with a built-in resource
	ActionException                   // a blocking rule matched, an exception allowed it
	ActionParamsRemoved               // requested without the parameters a $removeparam rule strips
	ActionNotFiltered                 // blocking is off for the page
)

func (a Action) String() string {
	switch a {
	case ActionBlocked:
		return "blocked"
	case ActionRedirected:
		return "redirected"
	case ActionException:
		return "allowed by exception"
	case ActionParamsRemoved:
		return "parameters removed"
	case ActionNotFiltered:
		return "not filtered"
	}
	return "allowed"
}

// LogEntry is one request of a page.
type LogEntry struct {
	Time     time.Time
	URL      string // as requested (at most maxLogURL bytes)
	Type     ReqType
	Action   Action
	Rule     string // the deciding rule ("" none)
	List     string // its list: a catalog ID, BuiltinID or UserListID
	Redirect string // ActionRedirected: the resource that answered
	NewURL   string // ActionParamsRemoved: the URL requested instead
	Frame    string // host of the requesting document
}

const (
	maxLogEntries = 500
	maxLogURL     = 2048
)

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// record appends e to the page's log (the oldest entry goes once full).
func (p *Page) record(e LogEntry) {
	e.Time = time.Now()
	e.URL, e.NewURL = clip(e.URL, maxLogURL), clip(e.NewURL, maxLogURL)
	p.logMu.Lock()
	defer p.logMu.Unlock()
	p.logged++
	if len(p.log) < maxLogEntries {
		p.log = append(p.log, e)
		return
	}
	p.log[p.logNext] = e
	p.logNext = (p.logNext + 1) % maxLogEntries
}

// Log returns the page's latest requests, oldest first, and how many
// requests were recorded in all (older ones are dropped).
func (p *Page) Log() ([]LogEntry, int64) {
	if p == nil {
		return nil, 0
	}
	p.logMu.Lock()
	defer p.logMu.Unlock()
	out := make([]LogEntry, 0, len(p.log))
	out = append(out, p.log[p.logNext:]...)
	out = append(out, p.log[:p.logNext]...)
	return out, p.logged
}

// ID identifies the page for PageByID (0 for pages not made by NewPage).
func (p *Page) ID() uint64 {
	if p == nil {
		return 0
	}
	return p.id
}

// Host is the page's top-level host.
func (p *Page) Host() string {
	if p == nil {
		return ""
	}
	return p.host
}
