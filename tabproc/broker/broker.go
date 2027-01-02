// Package broker owns the network authority of one tab.
package broker

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/contentblock"
	"browser/internal/coi"
	"browser/internal/csp"
	"browser/internal/navmime"
	"browser/internal/origin"
	"browser/internal/widgetid"
	"browser/netload"
	"browser/profile"
)

const MaxDocs = 4096

var ErrDenied = errors.New("broker: request denied")

// ErrSuperseded: a newer top-level navigation started before this one's
// response arrived.
var ErrSuperseded = errors.New("broker: navigation superseded")

type DocID uint64
type Doc struct {
	ViewSource bool
	// AddressSpace is the committed response space, immutable across DNS changes.
	AddressSpace  netload.AddressSpace
	BlobAuthority DocID  // auxiliary blob lifetime record; authority is its browser parent
	BlobPartition string // browser-only opener snapshot

	// PermissionsPolicy is retained from the browser-fetched response.
	PermissionsPolicy []string
	JSTier            profile.JSTier
	BlockPage         *contentblock.Page
	ID                DocID
	URL               *url.URL
	Origin            string
	Top               DocID
	Parent            DocID
	Sandbox           bool // the sandbox forces an opaque origin
	sandboxPolicy     PopupSandbox
	connect           *csp.List // enforced header CSP, for connect-src (connectcsp.go)
	DownloadsBlocked  bool
	ModalsBlocked     bool
	// Embedder is the document's Cross-Origin-Embedder-Policy (secure
	// contexts only), for the CORP check of its no-cors requests.
	Embedder coi.EmbedderPolicyValue
}
type Docs struct {
	blobDocs int
	mu       sync.Mutex
	docs     map[DocID]Doc
	changed  chan struct{} // closed (and replaced) when a document is removed
}

// removedSignal returns a channel closed at the next removal (Watch).
func (d *Docs) removedSignal() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.changed == nil {
		d.changed = make(chan struct{})
	}
	return d.changed
}

// signalRemoved wakes the watchers (d.mu held).
func (d *Docs) signalRemoved() {
	if d.changed != nil {
		close(d.changed)
		d.changed = nil
	}
}

var ids atomic.Uint64

func NewDocs() *Docs { return &Docs{docs: make(map[DocID]Doc)} }
func copyURL(u *url.URL) *url.URL {
	if u == nil {
		return nil
	}
	v := *u
	return &v
}
func (d *Docs) Get(id DocID) (Doc, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.docs[id]
	v.URL = copyURL(v.URL)
	return v, ok
}

// Top returns the top-level document (a tab has at most one).
func (d *Docs) Top() (Doc, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, v := range d.docs {
		if v.Parent == 0 {
			v.URL = copyURL(v.URL)
			return v, true
		}
	}
	return Doc{}, false
}

// Len returns how many documents are recorded.
// Find returns a document for which match is true (any, if several).
func (d *Docs) Find(match func(Doc) bool) (Doc, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, v := range d.docs {
		if v.BlobAuthority != 0 {
			continue
		}
		if match(v) {
			v.URL = copyURL(v.URL) // as Get: the record stays the broker's
			return v, true
		}
	}
	return Doc{}, false
}

func (d *Docs) Len() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.docs) - d.blobDocs
}

func (d *Docs) Remove(id DocID) {
	d.mu.Lock()
	defer d.mu.Unlock()
	removed := map[DocID]bool{id: true}
	for i := 0; i < MaxDocs; i++ {
		changed := false
		for k, v := range d.docs {
			if removed[k] || removed[v.Parent] {
				removed[k] = true
				delete(d.docs, k)
				if v.BlobAuthority != 0 {
					d.blobDocs--
				}
				changed = true
				d.signalRemoved()
			}
		}
		if !changed {
			break
		}
	}
}

// makeOpaque takes the origin of the tab's document id (and, for a
// sandbox, of its frames: the sandbox passes down).
func (d *Docs) makeOpaque(id DocID, sandbox bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.docs[id]
	if !ok {
		return ErrDenied
	}
	d.signalRemoved()
	v.Origin = ""
	if sandbox && !v.Sandbox {
		v.sandboxPolicy = PopupSandbox{On: true}
	}
	v.Sandbox = v.Sandbox || sandbox
	v.DownloadsBlocked = v.DownloadsBlocked || sandbox
	v.ModalsBlocked = v.ModalsBlocked || sandbox
	d.docs[id] = v
	if !v.Sandbox {
		return nil
	}
	done := map[DocID]bool{id: true}
	for i := 0; i < MaxDocs; i++ {
		changed := false
		for k, c := range d.docs {
			if !done[k] && done[c.Parent] {
				c.Origin, c.Sandbox = "", true
				c.sandboxPolicy = c.sandboxPolicy.restrict(v.sandboxPolicy)
				c.DownloadsBlocked = true
				c.ModalsBlocked = true
				d.docs[k] = c
				done[k] = true
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	return nil
}

// replaceAll makes v the only document: a tab hosts one top-level
// document, so a new one revokes every earlier document and frame.
func (d *Docs) replaceAll(v Doc) (DocID, error) {
	if v.Parent != 0 {
		return 0, ErrDenied
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	clear(d.docs)
	d.blobDocs = 0
	d.signalRemoved()
	return d.addLocked(v) // never an empty table in between
}

func (d *Docs) add(v Doc) (DocID, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.addLocked(v)
}

func (d *Docs) addLocked(v Doc) (DocID, error) {
	if len(d.docs) >= MaxDocs {
		return 0, ErrDenied
	}
	if v.Parent != 0 {
		p, ok := d.docs[v.Parent]
		if !ok {
			return 0, ErrDenied
		}
		v.Top = p.Top
		v.JSTier = p.JSTier
		v.BlockPage = p.BlockPage
		v.Sandbox = v.Sandbox || p.Sandbox
		v.sandboxPolicy = v.sandboxPolicy.restrict(p.sandboxPolicy)
		v.DownloadsBlocked = v.DownloadsBlocked || p.DownloadsBlocked
		v.ModalsBlocked = v.ModalsBlocked || p.ModalsBlocked
	}
	v.ID = DocID(ids.Add(1))
	if v.ID == 0 {
		return 0, ErrDenied
	}
	if v.Parent == 0 {
		v.Top = v.ID
	}
	if v.Sandbox {
		v.Origin = ""
	}
	v.URL = copyURL(v.URL)
	d.docs[v.ID] = v
	if v.BlobAuthority != 0 {
		d.blobDocs++
	}
	return v.ID, nil
}

type NetRequest struct {
	// wsTarget: set by WebSocketRequest only (a tab cannot), the ws(s)
	// URL whose handshake URL is the request's; an app's server policy
	// applies to it rather than to the http(s) URL.
	wsTarget    *url.URL
	Client      DocID
	URL         string
	Method      string
	Header      http.Header
	Body        []byte
	Dest        netload.Destination
	Mode        string
	Credentials string
	Redirect    netload.RedirectMode
	FrameParent DocID
	NavToken    uint64
	// TaintedOrigin: a cross-origin redirect tainted the request origin
	// ("Origin: null" from then on). It can only lower what the request
	// may read.
	TaintedOrigin bool
	// Replaces is, for a frame navigation, the document the frame shows
	// now: revoked (with its frames) when the new one commits. Only a
	// child of FrameParent is.
	Replaces DocID
	// UpgradeInsecure: the document asks for http URLs to be fetched
	// over https (CSP upgrade-insecure-requests). It can only make the
	// request more secure.
	UpgradeInsecure bool
	// Reload affects cache and history for a document's reload of its own URL.
	Reload     bool
	FormSubmit bool // tab hint for matching GET submissions, grants no authority
	// Upload names a body the tab sent ahead in pieces (too large for one
	// message: tabproc/host upload.go), which the host puts in Body.
	Upload uint64
}
type Net struct {
	BlobFetch  func(netload.Request, *Doc) (*netload.Response, error)
	SiteJSTier func(*url.URL) profile.JSTier
	// RetainDownloads hands attachment bodies to the trusted browser caller.
	// They must never be serialized to a tab. Default false for other callers.
	RetainDownloads bool

	wsOpen int // browser-owned WebSockets, including handshakes
	// An app process is dedicated to one installation for its lifetime.
	// nil is an ordinary web process and cannot receive app files.
	app         *url.URL
	invalidated <-chan struct{}
	Docs        *Docs
	Loader      *netload.Loader
	mu          sync.Mutex
	tokens      map[uint64]navGrant
	// The top-level URLs this tab committed (without fragments, newest
	// last), and until when the user's last back, forward or reload
	// lets one of them be fetched as the browser's navigation.
	visited []string
	// hist and histPos are the tab's session history as the broker
	// recorded it: the entries' URLs (without fragments; "" for a
	// local document the broker cannot name), oldest first, and the
	// entry the last commit was. histUntil is when the user's grant
	// ends; histOffset is the step the user asked for (back -1,
	// forward +1, a menu jump its offset): the grant is for that
	// entry alone, not for any page the tab was on.
	hist       []string
	histPos    int
	histOffset int
	histUntil  time.Time
	// histOrigins: origins of the top-level documents the tab committed
	// with their own (not opaque) origin, newest last, at most
	// maxVisited: a session history entry the tab reports may name any
	// URL of these (VisitedOrigin).
	histOrigins []string
	// sourceView: the URLs (requested, final) of the top-level source
	// view on screen, whose reload stays a source view.
	sourceView []string
	// navGen numbers the top-level document fetches: only the newest
	// one may commit a document (a superseded one that answers late
	// gets no authority). navChanged is closed (and replaced) when it
	// moves.
	navGen     uint64
	navChanged chan struct{}
	// Popup, when On, is the sandbox a sandboxed popup's tab inherited
	// from its opener (set once by the host before the first
	// navigation): every top-level document of the tab is opaque unless
	// SameOrigin, and may not download or open modal dialogs unless
	// allowed, whatever the tab claims.
	Popup PopupSandbox
	// OnHistoryCommit binds a top-level network document to its history
	// URL. addVisit is false for reloads and history loads. Called in
	// commit order under the navigation lock; the callback must not reenter Net.
	OnHistoryCommit func(id DocID, requested, final *url.URL, addVisit bool)
	// OnCommit, if set, is called after each new top-level document is
	// recorded (outside the broker's locks): the browser's UI follows the
	// committed document even if the tab reports nothing.
	OnCommit func()
	// AcceptNavigation checks the final URL and browser-owned opaque status
	// before committing. Source views retain their view-source: wrapper.
	AcceptNavigation func(*url.URL, *Doc, bool) bool
	// AcceptFrame checks a frame's browser-fetched final URL against the
	// process policy: a frame runs in its parent's process, so a site
	// without the process's GPU or hardware video permission is refused
	// there (no process of its own for a frame yet).
	AcceptFrame func(*url.URL) bool
	// UpgradeHTTP, if set, is HTTPS-Only mode for the tab's top-level
	// navigations (netload.Request.UpgradeHTTP: the browser's profile
	// decides, never the tab).
	UpgradeHTTP func(*url.URL) bool
	// failure is the last top-level navigation that failed with an error
	// the engine shows an interstitial for (TakeFailure).
	failure Failure
	// Auth, if set, asks the user for HTTP authentication credentials
	// for the tab's requests (auth.go: only while the request's document
	// and navigation are current).
	Auth netload.AuthPrompter
}

func NewNet(d *Docs, l *netload.Loader) *Net {
	if d == nil {
		d = NewDocs()
	}
	return &Net{Docs: d, Loader: l, tokens: make(map[uint64]navGrant)}
}

// NewWidgetNet binds a fresh broker to an installed app. There is no
// operation to convert an existing web process to an app, or vice versa.
func NewWidgetNet(l *netload.Loader, id widgetid.ID) (*Net, netload.WidgetInfo, error) {
	if !id.Valid() || l == nil || l.Widgets == nil {
		return nil, netload.WidgetInfo{}, ErrDenied
	}
	info, ok := l.Widgets(id.Origin())
	if !ok {
		return nil, netload.WidgetInfo{}, ErrDenied
	}
	n := NewNet(nil, l)
	n.app = &url.URL{Scheme: widgetid.Scheme, Host: string(id), Path: "/"}
	n.invalidated = info.Invalidated
	return n, info, nil
}

func (n *Net) allows(u *url.URL, dest netload.Destination) bool {
	if n.app == nil {
		if u != nil && u.Scheme == "blob" && n.BlobFetch != nil {
			return true
		}
		return validURL(u)
	}
	select {
	case <-n.invalidated:
		return false
	default:
	}
	if u == nil || n.Loader.CheckWidget(n.app, u, dest) != nil {
		return false
	}
	if u.Scheme == "blob" && n.BlobFetch != nil {
		return true
	}
	if u.Scheme == widgetid.Scheme {
		parsed, err := netload.ParseURL(u.String())
		return err == nil && parsed.String() == u.String() && u.Host == n.app.Host
	}
	return validURL(u)
}

// allowsWebSocket is allows for a WebSocket handshake to target (u its
// http(s) form): an app's policy for WebSockets applies to the target.
func (n *Net) allowsWebSocket(u, target *url.URL) bool {
	if n.app == nil {
		return validURL(u)
	}
	select {
	case <-n.invalidated:
		return false
	default:
	}
	return n.Loader.CheckWidgetWebSocket(n.app, target) == nil && validURL(u)
}

// FormContentType reports whether ct is a Content-Type an HTML form
// submits (what a page may POST to another origin without CORS).
func FormContentType(ct string) bool { return formType(ct) }

// formType: a Content-Type an HTML form submits.
func formType(ct string) bool {
	m, ok := netload.ParseMIMEType(ct)
	if !ok {
		return false
	}
	switch m.Essence() {
	case "application/x-www-form-urlencoded", "multipart/form-data", "text/plain":
		return true
	}
	return false
}

// committing reports whether a navigation response becomes a document:
// not a redirect left unfollowed, a 204 or 205 (the page stays), or an
// attachment (a download, fetched again by the browser).
func committing(resp *netload.Response, top bool) bool {
	return committingStatus(resp) && !isDownload(resp, top) // navdownload.go: as the engine decides
}

// committingStatus: not a redirect left unfollowed, a 204 or a 205.
func committingStatus(resp *netload.Response) bool {
	return !(resp.Status >= 300 && resp.Status < 400 || resp.Status == 204 || resp.Status == 205)
}

// maxDocURL bounds the URL a document record keeps (as request URLs).
const maxDocURL = 16384

func validURL(u *url.URL) bool {
	return u != nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil && u.Opaque == ""
}

// navGrant is what a navigation token allows: a top-level navigation
// to url, as the browser's own, or (from set) as one started by that
// document, which may be another tab's (a link it opened in a new tab).
type navGrant struct {
	url       string
	from      *Doc
	refPolicy string
	gen       uint64 // the navigation generation it was issued in
	opaque    bool   // the document is shown opaque (view-source)
	history   bool   // the user's history step or reload (no new visit)
}

func (n *Net) IssueNavToken(u *url.URL) uint64 { return n.issue(u, navGrant{}) }

// IssueRestoreToken loads a browser-restored entry without adding a visit.
func (n *Net) IssueRestoreToken(u *url.URL) uint64 {
	return n.issue(u, navGrant{history: true})
}

// IssueViewSourceToken is IssueNavToken for view-source: of u: the
// document is recorded opaque (it shows u's source, runs nothing of it).
func (n *Net) IssueViewSourceToken(u *url.URL) uint64 { return n.issue(u, navGrant{opaque: true}) }

// nextNav starts a new top-level navigation generation, superseding
// the running one; n.mu is held.
func (n *Net) nextNav() uint64 {
	n.navGen++
	if n.navChanged != nil {
		close(n.navChanged)
		n.navChanged = nil
	}
	return n.navGen
}

// CommitLocal records the opaque document of a browser navigation the
// tab makes without the network (data:, about:blank): the previous
// document's authority ends there, as do older navigation tokens and
// running top-level fetches. It returns the document's ID.
func (n *Net) CommitLocal() (DocID, error) { return n.commitLocal(0) }

// NavGen returns the top-level navigation generation: it changes with
// each navigation the browser asks for, each top-level fetch and each
// local commit.
func (n *Net) NavGen() uint64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.navGen
}

// CommitLocalAt is CommitLocal only while no navigation began since
// generation gen (NavGen): ErrDenied after one.
func (n *Net) CommitLocalAt(gen uint64) (DocID, error) {
	if gen == 0 {
		return 0, ErrDenied
	}
	return n.commitLocal(gen)
}

func (n *Net) commitLocal(gen uint64) (DocID, error) {
	if n.app != nil {
		return 0, ErrDenied
	}
	n.mu.Lock()
	if gen != 0 && gen != n.navGen {
		n.mu.Unlock()
		return 0, ErrDenied
	}
	if n.AcceptNavigation != nil && !n.AcceptNavigation(&url.URL{Scheme: "about", Opaque: "blank"}, nil, true) {
		n.mu.Unlock()
		return 0, ErrDenied
	}
	clear(n.tokens)
	n.nextNav()
	n.histUntil, n.histOffset, n.sourceView = time.Time{}, 0, nil // a history grant ends here too
	// Opaque by its Origin, not by Sandbox: the frames it hosts keep
	// their own origins and credentials (a sandbox would pass down).
	local := Doc{URL: &url.URL{Scheme: "about", Opaque: "blank"}}
	local.applySandbox(n.Popup)
	// A local document is an entry too (its URL is nothing the broker
	// records): back from it steps to the entry before it.
	n.histEntry("")
	id, err := n.Docs.replaceAll(local)
	n.mu.Unlock()
	if err == nil && n.OnCommit != nil {
		n.OnCommit() // the UI follows, as for any commit
	}
	return id, err
}

// maxVisited bounds Net.visited.
const maxVisited = 64

// GrantHistory: the user pressed back, forward or reload (offset: the
// history step, as the tab's engine takes it). For a short while, one
// top-level GET of the entry the step lands on goes as the browser's
// navigation (no initiator: SameSite=Strict cookies are sent, as for
// any history step), not with the current document's authority. The
// entry is one the broker recorded at commit, and it is that entry
// alone: a tab cannot spend the user's back on another page it was on.
func (n *Net) GrantHistory(offset int64) {
	if offset > maxVisited {
		offset = maxVisited
	} else if offset < -maxVisited {
		offset = -maxVisited
	}
	n.mu.Lock()
	n.histUntil, n.histOffset = time.Now().Add(15*time.Second), int(offset)
	n.mu.Unlock()
}

// histEntry records a new session history entry (its URL without a
// fragment, or "" for a local document the broker cannot name): the
// entries after the current one are gone, as in the engine; n.mu is held.
func (n *Net) histEntry(s string) {
	n.hist = append(n.hist[:min(n.histPos+1, len(n.hist))], s)
	n.histPos = len(n.hist) - 1
	if len(n.hist) > maxVisited {
		n.hist = n.hist[1:]
		n.histPos--
	}
}

// visit records a committed top-level URL; n.mu is held.
func (n *Net) visit(u *url.URL) {
	if u == nil {
		return
	}
	s := withoutFragment(u)
	n.visited = slices.DeleteFunc(n.visited, func(v string) bool { return v == s })
	n.visited = append(n.visited, s)
	if len(n.visited) > maxVisited {
		n.visited = slices.Delete(n.visited, 0, len(n.visited)-maxVisited)
	}
}

// VisitedOrigin reports whether the tab may name u in the session
// history it reports: a URL it committed or the browser restored in it
// (exactly), or any URL of an origin it committed a top-level document of
// with that origin (a page's pushState stays on its own origin, whose
// authority the tab had). Restoring the list later loads its entries as
// the browser's navigations, so an opaque document (CSP sandbox,
// view-source, a book) or a restored entry vouches for its own URL only.
func (n *Net) VisitedOrigin(u *url.URL) bool {
	if u == nil || u.Host == "" {
		return false
	}
	o := origin.FromURL(u)
	if o.IsOpaque() {
		return false
	}
	s, os := withoutFragment(u), o.String()
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Contains(n.visited, s) || slices.Contains(n.histOrigins, os)
}

// visitOrigin records the origin of a top-level document committed with
// its own origin; n.mu is held.
func (n *Net) visitOrigin(u *url.URL) {
	o := origin.FromURL(u)
	if o.IsOpaque() {
		return
	}
	s := o.String()
	n.histOrigins = slices.DeleteFunc(n.histOrigins, func(v string) bool { return v == s })
	n.histOrigins = append(n.histOrigins, s)
	if len(n.histOrigins) > maxVisited {
		n.histOrigins = slices.Delete(n.histOrigins, 0, len(n.histOrigins)-maxVisited)
	}
}

// Restored records the session history the browser restores in the tab
// (its own list, from the saved session, and current the entry it
// shows), as committed ones: the user's back and forward to them are
// history steps, as in one process.
func (n *Net) Restored(us []*url.URL, current int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.hist = n.hist[:0]
	for _, u := range us {
		n.hist = append(n.hist, withoutFragment(u))
		n.visit(u)
	}
	n.histPos = len(n.hist) - 1
	if current >= 0 && current < len(n.hist) {
		n.histPos = current
	}
}

// historyStep reports (and uses up) the user's grant for a history step
// to u: the entry the user's back, forward or jump lands on, one the
// broker recorded at commit.
func (n *Net) historyStep(u *url.URL) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if time.Now().After(n.histUntil) {
		return false
	}
	i := n.histPos + n.histOffset
	if i < 0 || i >= len(n.hist) || n.hist[i] == "" || n.hist[i] != withoutFragment(u) {
		return false
	}
	n.histUntil, n.histPos = time.Time{}, i
	return true
}

func withoutFragment(u *url.URL) string {
	c := *u
	c.Fragment, c.RawFragment = "", ""
	return c.String()
}

// IssueNavTokenFrom is IssueNavToken for a navigation the document from
// started (from another tab's broker records): the request carries its
// URL as initiator and referrer (with referrer policy refPolicy), as a
// link it followed would.
func (n *Net) IssueNavTokenFrom(u *url.URL, from Doc, refPolicy string) uint64 {
	if from.URL == nil {
		return 0
	}
	from.URL = copyURL(from.URL)
	return n.issue(u, navGrant{from: &from, refPolicy: refPolicy})
}

func (n *Net) issue(u *url.URL, g navGrant) uint64 {
	if !n.allows(u, netload.DestDocument) || n.app != nil && (g.from != nil || g.opaque) || len(u.String()) > 16384 {
		return 0
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	// Only the newest navigation the browser asked for may happen: an
	// older token the tab kept is void (it is browser authority), and so
	// is a top-level fetch already running (its commit would void this
	// token).
	clear(n.tokens)
	g.gen = n.nextNav()
	// Random, not sequential: the token alone lets a tab make a
	// browser-class (no address rules) document fetch, so it must not be
	// guessable from an earlier one. A wrong guess burns the token.
	for range 4 {
		var b [8]byte
		rand.Read(b[:])
		id := binary.LittleEndian.Uint64(b[:])
		if _, dup := n.tokens[id]; id != 0 && !dup {
			g.url = u.String()
			n.tokens[id] = g
			return id
		}
	}
	return 0
}
func forbidden(k string) bool {
	k = strings.ToLower(k)
	if strings.HasPrefix(k, "sec-") || strings.HasPrefix(k, "proxy-") {
		return true
	}
	switch k {
	case "date", "dnt", "permissions-policy", "set-cookie", "x-http-method", "x-http-method-override", "x-method-override", "cookie", "cookie2", "host", "origin", "referer", "connection", "content-length", "transfer-encoding", "te", "trailer", "upgrade", "expect", "accept-encoding", "accept-charset", "access-control-request-method", "access-control-request-headers", "keep-alive", "via":
		return true
	}
	return false
}
func token(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range []byte(s) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c))) {
			return false
		}
	}
	return true
}
func (n *Net) Build(r NetRequest) (netload.Request, error) {
	q, _, err := n.build(r)
	return q, err
}

// build is Build, and for a browser navigation the generation its token
// was issued in (do refuses it once a newer one started).
func (n *Net) build(r NetRequest) (netload.Request, navGrant, error) {
	var g navGrant
	q, err := n.buildGrant(r, &g)
	return q, g, err
}

func (n *Net) buildGrant(r NetRequest, grant *navGrant) (netload.Request, error) {
	q := netload.Request{}
	deny := func() (netload.Request, error) { return netload.Request{}, ErrDenied }
	if len(r.URL) > 16384 || len(r.Body) > 8<<20 || len(r.Method) > 32 || len(r.Header) > 128 || r.Dest < netload.DestEmpty || r.Dest > netload.DestObject || r.Redirect < netload.RedirectFollow || r.Redirect > netload.RedirectManual {
		return deny()
	}
	u, err := url.Parse(r.URL)
	if err != nil || r.wsTarget == nil && !n.allows(u, r.Dest) || r.wsTarget != nil && !n.allowsWebSocket(u, r.wsTarget) {
		return deny()
	}
	q.URL = u
	q.Method = r.Method
	if q.Method == "" {
		q.Method = "GET"
	}
	if !token(q.Method) {
		return deny()
	}
	switch strings.ToUpper(q.Method) {
	case "CONNECT", "TRACE", "TRACK":
		return deny()
	}
	switch r.Mode {
	case "navigate", "cors", "no-cors", "same-origin":
	default:
		return deny()
	}
	switch r.Credentials {
	case "omit":
		q.Credentials = netload.CredentialsOmit
	case "same-origin":
		q.Credentials = netload.CredentialsSameOrigin
	case "include":
		q.Credentials = netload.CredentialsInclude
	default:
		return deny()
	}
	q.Dest = r.Dest
	q.Redirect = r.Redirect
	if r.Dest == netload.DestDocument {
		q.UpgradeHTTP = n.UpgradeHTTP
	}
	if r.UpgradeInsecure {
		// the page's upgrade-insecure-requests: every http URL, also
		// one the user allowed over http (it only adds upgrades)
		q.UpgradeHTTP = func(*url.URL) bool { return true }
	}
	docNav := r.Dest == netload.DestDocument || r.Dest == netload.DestIframe
	if docNav != (r.Mode == "navigate") {
		return deny()
	}
	if r.Dest == netload.DestDocument && r.NavToken == 0 {
		// A top-level navigation started by one of the tab's documents
		// (a link, a form, a script): built with that document's
		// authority, never as the browser's own (no token, so no
		// browser-class fetch). The new document has no ancestors.
		d, ok := n.Docs.Get(r.Client)
		if !ok || r.FrameParent != 0 {
			return deny()
		}
		q.Initiator = copyURL(d.URL)
		q.Referrer = copyURL(d.URL)
		if d.Origin == "" {
			q.Initiator = &url.URL{Scheme: "about", Opaque: "blank"}
			q.NoReferrer = true
		}
		// History API changes may alter the path without a network
		// commit. The tab's reload bit is its own word: it sets the cache
		// mode, but only a reload of the document's own URL skips a new
		// visit (that URL is already the history entry). One to another
		// URL of the origin is a navigation the tab could be hiding from
		// the user's history, so it is recorded like any other.
		if r.Reload && d.Parent == 0 && d.URL != nil &&
			(withoutFragment(u) == withoutFragment(d.URL) || d.Origin != "" && origin.FromURL(u).Serialize() == d.Origin) {
			q.Cache = netload.CacheNoCache
			if withoutFragment(u) == withoutFragment(d.URL) {
				grant.history = true
			}
		}
		if (r.Method == "" || strings.EqualFold(r.Method, "GET")) && len(r.Body) == 0 && n.historyStep(u) {
			q.Initiator, q.Referrer, q.NoReferrer = nil, nil, true // the user's history step
			grant.history = true
		}
	} else if r.Dest == netload.DestDocument {
		if r.Client != 0 || r.FrameParent != 0 {
			return deny()
		}
	} else {
		if r.NavToken != 0 {
			return deny()
		}
		d, ok := n.Docs.Get(r.Client)
		if !ok {
			return deny()
		}
		// connect-src (connectcsp.go): the parent holds the
		// document's own response policy, so the tab can neither
		// skip nor widen it. A WebSocket is checked at its ws: URL
		// (websocket.go), not at the handshake's http form.
		if r.Dest == netload.DestEmpty && r.wsTarget == nil && !connectAllowed(d.connect, u, false) {
			return deny()
		}
		client := d
		if r.Dest == netload.DestIframe {
			if r.FrameParent != r.Client {
				return deny()
			}
		} else if r.FrameParent != 0 {
			return deny()
		}
		top, ok := n.Docs.Get(d.Top)
		if !ok {
			return deny()
		}
		q.Initiator = copyURL(d.URL)
		q.TopLevel = copyURL(top.URL)
		if top.Origin == "" {
			q.TopLevel = &url.URL{Scheme: "about", Opaque: "blank"}
		}
		q.Referrer = copyURL(d.URL)
		if d.Origin == "" {
			q.Initiator = &url.URL{Scheme: "about", Opaque: "blank"}
			q.NoReferrer = true
			q.Credentials = netload.CredentialsOmit
			// its address space is its own (a sandboxed page's URL) or
			// its creator's (data:, about:): not public by its origin
			q.InitiatorAddressSpace = n.docSpace(d)
		}
		if d.Origin == "" || top.Origin == "" {
			// The real context for the Mixed Content rules: an
			// opaque https document is still a secure context, and
			// the about:blank stand-ins above would let its http
			// subresources through (websocket.go passes the
			// committed URLs for the same reason).
			q.MixedContext = &netload.MixedContext{Initiator: copyURL(d.URL), TopLevel: copyURL(top.URL)}
		}
		site := netload.CookiePartitionKey(top.URL)
		for i := 0; i < MaxDocs; i++ {
			if d.Origin == "" || site == "" || netload.CookiePartitionKey(d.URL) != site {
				q.CrossSiteAncestor = true
			}
			if d.Parent == 0 {
				break
			}
			d, ok = n.Docs.Get(d.Parent)
			if !ok || i == MaxDocs-1 {
				return deny()
			}
		}
		if r.Mode == "same-origin" && !origin.FromURL(q.Initiator).SameOrigin(origin.FromURL(u)) {
			return deny()
		}
		if r.Mode == "same-origin" {
			initiator := origin.FromURL(q.Initiator)
			q.CheckRedirect = func(h *netload.RedirectHop) error {
				if !origin.SameOriginURL(initiator, h.URL) {
					return ErrDenied
				}
				return nil
			}
		}
		if r.Dest == netload.DestEmpty && r.wsTarget == nil && !client.connect.Empty() {
			// CSP3 §4.1.3: connect-src holds for every redirect
			// hop too, and the parent follows the tab's redirects.
			prev := q.CheckRedirect
			q.CheckRedirect = func(h *netload.RedirectHop) error {
				if prev != nil {
					if err := prev(h); err != nil {
						return err
					}
				}
				if h == nil || h.URL == nil || h.Index > 32 {
					return nil
				}
				if !connectAllowed(client.connect, h.URL, true) {
					return ErrDenied
				}
				return nil
			}
		}
	}
	q.Header = make(http.Header)
	size := 0
	for k, vs := range r.Header {
		if len(k) > 65536 || !token(k) || len(vs) > 128 {
			return deny()
		}
		size += len(k)
		if size > 65536 {
			return deny()
		}
		for _, v := range vs {
			size += len(v)
			if size > 65536 || strings.ContainsAny(v, "\r\n\x00") {
				return deny()
			}
			if !forbidden(k) {
				q.Header.Add(k, v)
			}
		}
	}
	q.Body = append([]byte(nil), r.Body...)
	if docNav {
		// A navigation is what a link or a form sends: GET, or a form's
		// POST (a browser token: GET only), with no header of the page's
		// but a form's Content-Type; a POST carries the document's
		// Origin. Anything else would be a request a page may only make
		// after a CORS preflight. Its redirects are followed here: a
		// 3xx of another origin never reaches the tab.
		m := strings.ToUpper(q.Method)
		ct := q.Header.Get("Content-Type")
		q.Header = make(http.Header)
		switch {
		case m == "GET" && len(q.Body) == 0:
		case m == "POST" && r.NavToken == 0 && formType(ct):
			q.Header.Set("Content-Type", ct)
			org := "null"
			if d, ok := n.Docs.Get(r.Client); ok && d.Origin != "" {
				org = d.Origin
			}
			q.Header.Set("Origin", org)
		default:
			return deny()
		}
		q.Method = m
		q.Redirect = netload.RedirectFollow
	}
	if r.Dest == netload.DestDocument && r.NavToken != 0 {
		n.mu.Lock()
		g, ok := n.tokens[r.NavToken]
		if ok {
			delete(n.tokens, r.NavToken)
		}
		n.mu.Unlock()
		if !ok || g.url != r.URL {
			return deny()
		}
		*grant = g
		if d := g.from; d != nil {
			q.Initiator, q.Referrer, q.ReferrerPolicy = copyURL(d.URL), copyURL(d.URL), g.refPolicy
			if d.Origin == "" {
				q.Initiator = &url.URL{Scheme: "about", Opaque: "blank"}
				q.Referrer, q.NoReferrer = nil, true
			}
		}
	}
	if n.app != nil {
		// Keep the process identity on every hop, even for opaque documents.
		q.TopLevel = copyURL(n.app)
		q.Credentials = netload.CredentialsOmit
		q.Referrer = nil
		q.NoReferrer = true
	}
	return q, nil
}
func (n *Net) Do(ctx context.Context, r NetRequest) (*netload.Response, *netload.Stream, error) {
	q, g, err := n.build(r)
	if err != nil {
		return nil, nil, err
	}
	return n.do(ctx, r, q, g)
}

// do fetches a request Build has made from r.
func (n *Net) do(ctx context.Context, r NetRequest, q netload.Request, grant navGrant) (*netload.Response, *netload.Stream, error) {
	if n.Loader == nil || n.Loader.Remote != nil {
		return nil, nil, ErrDenied
	}
	var blobResp *netload.Response
	if q.URL.Scheme == "blob" {
		if n.BlobFetch == nil {
			return nil, nil, ErrDenied
		}
		var src *Doc
		if r.NavToken != 0 {
			src = grant.from
		} else if d, ok := n.Docs.Get(r.Client); ok {
			src = &d
		} else {
			return nil, nil, ErrDenied
		}
		var err error
		blobResp, err = n.BlobFetch(q, src)
		if err != nil {
			return nil, nil, err
		}
		if r.Dest != netload.DestDocument && r.Dest != netload.DestIframe {
			return blobResp, nil, nil
		}
	}
	if r.Dest != netload.DestDocument && r.Dest != netload.DestIframe {
		return n.doSubresource(n.withAuth(ctx, r, 0), r, q) // auth.go
	}
	var gen uint64
	var from *Doc // a navigation's authority, for its failure record (nil: the browser's)
	if r.Dest == netload.DestDocument {
		n.mu.Lock()
		// A page navigation carries its document's authority, checked
		// by Build: a newer top-level document may have revoked it
		// since. Checked again under the lock commits take, so a
		// revoked document can never get a generation.
		if r.NavToken == 0 {
			d, ok := n.Docs.Get(r.Client)
			if !ok {
				n.mu.Unlock()
				return nil, nil, ErrDenied
			}
			if q.Initiator != nil { // else the user's history step (Build)
				from = &d
			}
		} else if grant.gen != n.navGen {
			// The browser issued a newer token since this one.
			n.mu.Unlock()
			return nil, nil, ErrSuperseded
		}
		gen = n.nextNav()
		n.mu.Unlock()
	}
	if r.Dest == netload.DestIframe {
		// Each redirect a frame navigation follows passes the parent's
		// COEP too, not only the final response.
		prev := q.CheckRedirect
		q.CheckRedirect = func(h *netload.RedirectHop) error {
			if !n.frameCORP(r.FrameParent, h.From, h.Header) {
				return ErrBlocked
			}
			if prev != nil {
				return prev(h)
			}
			return nil
		}
	}
	var pg *contentblock.Page
	if r.Dest == netload.DestDocument {
		if svc, ok := n.Loader.Blocker.(*contentblock.Service); ok {
			pg = svc.NewPage(q.URL, nil)
		}
	} else if d, ok := n.Docs.Get(r.Client); ok {
		pg = d.BlockPage
	}
	if pg != nil {
		ctx = contentblock.WithPage(ctx, pg)
	}
	ctx = n.withAuth(ctx, r, gen) // auth.go
	var resp *netload.Response
	var s *netload.Stream
	var err error
	if blobResp != nil {
		resp = blobResp
	} else {
		resp, s, err = n.Loader.FetchStream(ctx, q)
	}
	if err != nil && r.Dest == netload.DestDocument {
		// The authority it went with, taken before the fetch (a revoked
		// document never becomes the browser's own).
		if r.NavToken != 0 && grant.from != nil {
			d := *grant.from
			from = &d
		}
		browser := r.NavToken != 0 && grant.from == nil && !grant.opaque || r.NavToken == 0 && from == nil
		n.noteFailure(gen, q.URL, from, browser, err)
	}
	if err != nil || resp == nil {
		return resp, s, err
	}
	// Response policy filters belong here, before committing any document.
	if r.Dest == netload.DestDocument || r.Dest == netload.DestIframe {
		// The response URL is the server's (redirects): bound what each of
		// the table's entries keeps in the parent.
		if resp.URL == nil || len(resp.URL.String()) > maxDocURL {
			if s != nil {
				s.Close()
			}
			return nil, nil, ErrDenied
		}
		// A page's navigation cannot fetch a script its JavaScript tier
		// refuses by claiming a frame or document (doSubresource's gate);
		// the user's own navigations still show one as text.
		if !(r.NavToken != 0 && grant.from == nil) && n.navScriptRefused(r, resp) {
			if s != nil {
				s.Close()
			}
			return nil, nil, netload.ErrBlockedByClient
		}
		// A source view: the browser's view-source: navigation, or the
		// reload of the source view on screen (the engine keeps showing
		// source). Recorded opaque, and never a download.
		viewSource := grant.opaque
		if r.Dest == netload.DestDocument && r.NavToken == 0 {
			n.mu.Lock()
			viewSource = slices.Contains(n.sourceView, withoutFragment(q.URL))
			n.mu.Unlock()
		}
		if !viewSource && !committing(resp, r.Dest == netload.DestDocument) || viewSource && !committingStatus(resp) {
			if n.RetainDownloads && isDownload(resp, r.Dest == netload.DestDocument) {
				return resp, s, nil
			}
			// No document, so no record (a record would give the tab
			// that origin's authority); an attachment's bytes stay here.
			if s != nil {
				s.Close()
			}
			v := filterView(resp, func(k string) bool { return processingHeaders[k] || k == "Content-Disposition" })
			v.Client, v.Body = 0, nil
			return v, nil, nil
		}
		if r.Dest == netload.DestIframe && !n.frameAllowed(resp, r.FrameParent) {
			// A page that refuses to be framed by these ancestors never
			// reaches the tab (a compromised tab could read it).
			if s != nil {
				s.Close()
			}
			return nil, nil, ErrBlocked
		}
		org := origin.FromURL(resp.URL)
		v := Doc{URL: resp.URL, Parent: r.FrameParent, JSTier: n.Tier(resp.URL), AddressSpace: resp.AddressSpace}
		pp := resp.Header.Values("Permissions-Policy")
		ppSize := 0
		for _, line := range pp {
			ppSize += len(line) + 2
		}
		if ppSize <= 32<<10 {
			v.PermissionsPolicy = append([]string(nil), pp...)
		} else {
			// over the parser's bound: kept oversized so the engine's
			// parser ignores it, as it does in the browser process
			v.PermissionsPolicy = []string{strings.Repeat(" ", (32<<10)+1)}
		}
		if !org.IsOpaque() {
			v.Origin = org.Serialize()
		}
		if netload.IsPotentiallyTrustworthy(resp.URL) {
			v.Embedder = coi.ParseEmbedderPolicy(resp.Header).Value
		}
		// Opaque: a CSP sandbox, a view-source page, or a top-level book
		// (the engine's archive sandbox).
		policy := cspSandboxPolicy(resp.Header)
		if r.Dest == netload.DestDocument {
			policy = policy.restrict(n.Popup)
		}
		v.Sandbox = viewSource || r.Dest == netload.DestDocument && navmime.Book(resp) != ""
		v.applySandbox(policy)
		// connect-src (connectcsp.go): from the response the parent
		// fetched, as the engine's document list.
		v.connect = connectCSP(resp, viewSource)
		v.ViewSource = viewSource
		policyURL := resp.URL
		if viewSource {
			policyURL = &url.URL{Scheme: "view-source", Opaque: resp.URL.String()}
		}
		var id DocID
		var e error
		if r.Dest == netload.DestDocument {
			// Under n.mu: a newer navigation cannot start between the
			// check and the replacement.
			n.mu.Lock()
			client, live := n.Docs.Get(r.Client)
			policyFrom := grant.from
			if r.NavToken == 0 {
				policyFrom = &client
			}
			if gen != n.navGen {
				e = ErrSuperseded
			} else if r.NavToken == 0 && !live {
				// Started by a document revoked since (a frame its
				// parent navigated): it commits nothing. Frame
				// revocation takes n.mu too, so this cannot change
				// before the replacement.
				e = ErrDenied
			} else if n.AcceptNavigation != nil && !n.AcceptNavigation(policyURL, policyFrom, v.Sandbox) {
				e = ErrDenied
			} else {
				if old, ok := n.Docs.Top(); ok && old.BlockPage != nil {
					old.BlockPage.Close()
				}
				v.BlockPage = pg
				id, e = n.Docs.replaceAll(v)
				clear(n.tokens) // a new page: no earlier navigation is pending
				// A source view records nothing: its plain URL would
				// load as a document of the page's origin (Back, a
				// restored entry), an authority the view never had.
				if !viewSource {
					n.visit(resp.URL)
					if !grant.history {
						// A new entry, unless this commit was the
						// user's step to one already recorded.
						n.histEntry(withoutFragment(resp.URL))
					}
				}
				if v.Origin != "" && !v.Sandbox && !viewSource {
					n.visitOrigin(resp.URL)
				}
				n.sourceView = nil
				if viewSource {
					n.sourceView = []string{withoutFragment(q.URL), withoutFragment(resp.URL)}
				}
				if e == nil && !viewSource && n.OnHistoryCommit != nil {
					n.OnHistoryCommit(id, copyURL(q.URL), copyURL(resp.URL), !grant.history)
				}
			}
			n.mu.Unlock()
			if e == nil && n.OnCommit != nil {
				n.OnCommit()
			}
		} else if n.AcceptFrame != nil && !n.AcceptFrame(resp.URL) {
			e = ErrDenied
		} else {
			// A frame of a revoked document has no parent any more.
			id, e = n.Docs.add(v)
			if e == nil && r.Replaces != 0 {
				n.mu.Lock() // see the top-level commit above
				if old, ok := n.Docs.Get(r.Replaces); ok && old.Parent == r.FrameParent && r.Replaces != id {
					n.Docs.Remove(r.Replaces)
				}
				n.mu.Unlock()
			}
		}
		if e != nil {
			if s != nil {
				s.Close()
			}
			return nil, nil, e
		}
		resp.Client = uint64(id)
	}
	return resp, s, nil
}

// OpaqueClient records that the engine made a document opaque: with id,
// the tab's record id loses its origin in place (its ID stays); without,
// a new opaque record for a frame under parent the browser fetched
// nothing for (data:, a sandboxed about:blank or srcdoc), with the
// frame's URL when it is data:, about: or blob: (else about:blank). An
// opaque record has less authority than any other: it is never
// refused for that reason, only for an unknown document or the
// documents limit.
func (n *Net) OpaqueClient(parent, id DocID, sandbox bool, claimed string) (DocID, error) {
	n.mu.Lock() // as commits and revocations
	defer n.mu.Unlock()
	if id != 0 {
		return id, n.Docs.makeOpaque(id, sandbox)
	}
	if parent == 0 {
		return 0, ErrDenied // a tab has one top-level record
	}
	u := &url.URL{Scheme: "about", Opaque: "blank"}
	if c, err := url.Parse(claimed); err == nil && claimed != "" {
		switch strings.ToLower(c.Scheme) {
		case "data", "about", "blob":
			u = c
		}
	}
	doc := Doc{URL: u, Parent: parent}
	if p, ok := n.Docs.Get(parent); ok {
		// A local-scheme document inherits its creator's enforced
		// header policies, as the engine's policy container does
		// (connectcsp.go): the tab cannot shed connect-src by moving
		// its fetches into its about:blank frame.
		doc.connect = p.connect
	}
	doc.applySandbox(PopupSandbox{On: sandbox})
	return n.Docs.add(doc)
}

// docSpace is the address space of an opaque document's requests: that
// of the nearest document of the chain with a network URL (the browser
// recorded it from a response: claimed URLs of opaque records are never
// http, https or file). Public if there is none.
func (n *Net) docSpace(d Doc) netload.AddressSpace {
	for i := 0; i < MaxDocs; i++ {
		if d.URL != nil {
			switch strings.ToLower(d.URL.Scheme) {
			case "http", "https":
				if n.Loader != nil {
					return n.Loader.HostAddressSpace(d.URL.Hostname())
				}
				return netload.AddressPublic
			case "file":
				return netload.AddressLoopback
			}
		}
		if d.Parent == 0 {
			break
		}
		p, ok := n.Docs.Get(d.Parent)
		if !ok {
			break
		}
		d = p
	}
	return netload.AddressPublic
}

// RevokeFrame removes a frame and its descendants from this tab. Unknown
// IDs and top-level documents are ignored. Serialize with document commits.
func (n *Net) RevokeFrame(id DocID) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if d, ok := n.Docs.Get(id); ok && d.Parent != 0 {
		n.Docs.Remove(id)
	}
}

// BlobDocument gives an engine document a distinct lifetime even when an
// inherited blank document keeps its creator's network client. It grants no
// authority beyond the parent already held by this tab.
func (n *Net) BlobDocument(parent DocID) (DocID, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	p, ok := n.Docs.Get(parent)
	if !ok || p.BlobAuthority != 0 {
		return 0, ErrDenied
	}
	return n.Docs.add(Doc{URL: &url.URL{Scheme: "about", Opaque: "blank"}, Parent: parent, Origin: p.Origin, BlobAuthority: parent, connect: p.connect})
}

// RecordCount includes auxiliary lifetime records for resource admission.
func (d *Docs) RecordCount() int { d.mu.Lock(); defer d.mu.Unlock(); return len(d.docs) }

// DocumentAddressSpace uses only committed browser records.
func (n *Net) DocumentAddressSpace(d Doc) netload.AddressSpace {
	for i := 0; i < 64; i++ {
		if d.AddressSpace != netload.AddressUnknown {
			return d.AddressSpace
		}
		// Unknown network responses (notably proxy responses) carry no
		// authority to inherit a more private creator's address space.
		if d.URL == nil {
			break
		}
		switch strings.ToLower(d.URL.Scheme) {
		case "about", "blob", "data":
			// Only local records inherit their creator's space.
		case "file":
			return netload.AddressLoopback
		default:
			return netload.AddressPublic
		}
		if d.Parent == 0 {
			break
		}
		var ok bool
		d, ok = n.Docs.Get(d.Parent)
		if !ok {
			break
		}
	}
	return netload.AddressPublic
}
