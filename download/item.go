package download

import (
	"net/url"
	"time"

	"browser/netload"
	"browser/profile"
)

// State is the state of a download.
type State int

const (
	// StateInProgress: transferring (or queued behind the concurrency
	// cap, or waiting for the user to choose where to save it).
	StateInProgress State = iota
	// StatePaused: stopped by the user; Resume continues (with an HTTP
	// Range request when the server supports it).
	StatePaused
	// StateWarning: the transfer is done (or still running) but the file
	// stays under its temporary name until the user keeps or discards it
	// (dangerous file type, insecure download).
	StateWarning
	// StateComplete: the file is in place.
	StateComplete
	// StateCancelled: cancelled or discarded; nothing is left on disk.
	StateCancelled
	// StateFailed: interrupted by an error; Retry restarts or resumes it.
	StateFailed
	// StateBlocked: refused before anything was written (too many
	// downloads, a profile directory target, ...).
	StateBlocked
)

func (s State) String() string {
	switch s {
	case StateInProgress:
		return "in progress"
	case StatePaused:
		return "paused"
	case StateWarning:
		return "warning"
	case StateComplete:
		return "complete"
	case StateCancelled:
		return "cancelled"
	case StateFailed:
		return "failed"
	case StateBlocked:
		return "blocked"
	}
	return "unknown"
}

// Active reports a download that may still write to disk.
// NeedsDecision reports whether the download waits for the user to keep
// or discard it (a warning not yet accepted).
func (it Item) NeedsDecision() bool {
	if it.Kept {
		return false
	}
	return it.State == StateWarning || it.Warning != WarnNone && it.State == StateInProgress
}

func (s State) Active() bool { return s == StateInProgress || s == StateWarning }

// Warning is why a download needs the user's confirmation.
type Warning int

const (
	WarnNone Warning = iota
	// WarnDangerous: "This type of file can harm your computer"
	// (DangerOf).
	WarnDangerous
	// WarnInsecure: an http: download started from a secure (https:)
	// page (Chromium's insecure download blocking).
	WarnInsecure
)

// Item is a snapshot of one download.
type Item struct {
	ID       int64
	URL      string // final URL (after redirects)
	Referrer string // page that started it ("" if browser-initiated or private)
	MIME     string
	Name     string // file name (without directory)
	Path     string // target path (the file once complete)
	Received int64  // bytes written
	Total    int64  // expected size, -1 unknown
	State    State
	Warning  Warning
	Err      string // why it failed or was blocked
	Start    time.Time
	End      time.Time
	// Speed is the recent transfer rate in bytes per second (0 when not
	// transferring).
	Speed float64
	// Waiting: the download waits for something (a save location, a free
	// transfer slot, the user's permission for multiple downloads).
	Waiting string
	// CanPause/CanResume/CanRetry say which actions make sense now.
	CanPause  bool
	CanResume bool
	CanRetry  bool
	// Executable: the browser never opens this file itself (IsExecutable).
	Executable bool
	// Kept: the user accepted the download's warning (Manager.Keep); a
	// running download keeps its Warning until it completes.
	Kept bool
	// Missing: a completed download whose file is gone (checked when the
	// list is shown).
	Missing bool
}

// Request describes a download to start.
type Request struct {
	URL         *url.URL
	Method      string // "" = GET
	Body        []byte
	ContentType string // of Body
	// Initiator is the document that started the download (nil:
	// browser-initiated, e.g. a typed URL); TopLevel its top-level
	// document.
	Initiator *url.URL
	TopLevel  *url.URL
	// InitiatorOrigin is the serialized effective origin of the initiating
	// document ("null" when opaque, "" when unknown: then it is derived
	// from Initiator). about:blank and about:srcdoc documents inherit their
	// creator's origin, which their URL does not show. It keys the
	// automatic-download permission and decides whether a download
	// attribute name may name the response (same origin only).
	InitiatorOrigin string
	// Frame marks a download started by (or for) a document in a frame.
	// Its requests are nested navigations for cookies, like a frame's
	// download in Chromium (which carries the frame's IsolationInfo):
	// the site for cookies is TopLevel's site, or none when the frame is
	// cross-site, so third-party cookie blocking and SameSite apply. A
	// top-level download is a top-level navigation.
	Frame bool
	// InitiatorAddressSpace is the initiator's IP address space (private
	// network access checks of the fetch).
	InitiatorAddressSpace netload.AddressSpace
	// ReferrerPolicy of the initiating link.
	ReferrerPolicy string
	NoReferrer     bool
	// Suggested is the <a download> attribute value ("" if none).
	Suggested string

	// Page-initiated downloads go through the automatic-downloads
	// limiter (limiter.go): Tab identifies the page (any comparable
	// value), Activation is the time of its last user activation (zero:
	// never). A browser-initiated download (UserInitiated) is never
	// limited. Permissions, if set, holds the page's per-site decisions
	// in place of Config.Permissions (a container tab's own).
	Tab           any
	Activation    time.Time
	UserInitiated bool
	Permissions   *profile.PrefStore
	// SaveAs always asks where to save, whatever Prefs.AskWhereToSave
	// says (the context menu's "Save link as…", "Save image as…" and
	// "Save as…", like Chromium's save-as downloads).
	SaveAs bool
	// Loader, if set, fetches the download (and its retries and
	// resumptions in this session) instead of Config.Loader: the loader
	// of the tab's profile, so that a download started in a container or
	// private tab sends and stores that profile's cookies, not the main
	// profile's. Not persisted: a download restored at the next start
	// resumes with Config.Loader.
	Loader *netload.Loader
	// CrossSiteAncestor is netload.Request.CrossSiteAncestor of the
	// initiating document (a frame under a cross-site frame, an opaque
	// origin).
	CrossSiteAncestor bool
}

func (r *Request) method() string {
	if r.Method == "" {
		return "GET"
	}
	return r.Method
}
