package download

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"browser/netload"
	"browser/profile"
)

// Limits.
const (
	// DefaultMaxActive is how many downloads transfer at once; more wait
	// for a free slot.
	DefaultMaxActive = 6
	// maxLive bounds the downloads that are queued, transferring or
	// waiting for the user; more are refused.
	maxLive = 64
	// maxItems bounds the list (history); the oldest finished entries go.
	maxItems = 1000
	// maxDownloadBytes is the body limit of a download (the disk is the
	// real limit: see minFreeBytes).
	maxDownloadBytes = 1 << 44
	// minFreeBytes: a download fails rather than leave less free space.
	minFreeBytes = 64 << 20
	// stallTimeout: a transfer that receives nothing for this long fails
	// (and is resumed automatically when the server supports it).
	stallTimeout = 2 * time.Minute
	// maxAutoResume bounds the automatic resumptions after network errors.
	maxAutoResume  = 5
	notifyInterval = 200 * time.Millisecond
)

// Store persists the download list (profile.DownloadHistory). nil keeps
// it in memory.
type Store interface {
	Load() []byte
	Save(data []byte) error
}

// SaveRequest asks the user where to save a download (Prefs.AskWhereToSave).
type SaveRequest struct {
	ID   int64
	Dir  string // suggested directory
	Name string // suggested file name
	// Reply must be called exactly once (any goroutine): the chosen
	// absolute path, ok=false to cancel the download. A path naming an
	// existing file replaces it (the dialog confirms that first).
	Reply func(path string, ok bool)
}

// Config configures a Manager.
type Config struct {
	// Loader fetches downloads (<a download>, resumption, retry). Use the
	// profile's loader: cookies and network partitions apply.
	Loader *netload.Loader
	// Dir returns the configured download directory ("" = DefaultDir);
	// AskWhereToSave reports Prefs.AskWhereToSave. Both may be nil.
	Dir            func() string
	AskWhereToSave func() bool
	// AskSave shows the save dialog; nil never asks.
	AskSave func(SaveRequest)
	// AskPermission asks whether origin may download files automatically
	// (the answer is remembered); nil refuses. reply may be called on any
	// goroutine. AskTabPermission, if set, is used instead: it also gets
	// the tab whose page asks (Request.Tab), so that the prompt shows
	// only while that tab is shown, and decide's user=false refuses this
	// request without remembering anything (no window to ask in, the tab
	// closed).
	AskPermission    func(origin string, reply func(allow bool))
	AskTabPermission func(tab any, origin string, decide func(allow, user bool))
	// Permissions stores the user's per-site automatic-download
	// decisions (sitepref.go): the profile's permission prefs, in memory
	// for a private profile. nil keeps the answers for the session.
	Permissions *profile.PrefStore
	// OneFreeDownload reports whether a page may start one download per
	// tab without a user gesture (Chromium's behaviour: the user's
	// setting, off by default, see the package function of the same
	// name). nil: never.
	OneFreeDownload func() bool
	// Store persists the list; nil (and Private) keep it in memory.
	Store Store
	// Private: a private profile. Nothing is persisted, and downloaded
	// files are marked as coming from the web without recording URLs.
	Private bool
	// ProtectedDirs are never written to, nor anything below them (the
	// profile directory).
	ProtectedDirs []string
	// MaxActive bounds concurrent transfers (default DefaultMaxActive).
	MaxActive int
	// OnStart is called (any goroutine) when a download starts, e.g. to
	// show the downloads bubble.
	OnStart func(Item)
	// MarkFromWeb and Space replace the OS integration in tests (nil:
	// shell.MarkFromWeb, profile.DiskFree).
	MarkFromWeb func(path, sourceURL, referrerURL string) error
	Space       func(dir string) (free int64, ok bool)
	// Now replaces time.Now in tests.
	Now func() time.Time
}

// Manager runs downloads and keeps their list. Its methods are safe for
// concurrent use.
type Manager struct {
	cfg   Config
	slots chan struct{}

	mu       sync.Mutex
	jobs     []*job // oldest first
	byID     map[int64]*job
	nextID   int64
	reserved map[string]bool // target and temporary paths of live downloads (pathKey)
	subs     map[int]func()
	nextSub  int
	lim      limiter
	closed   bool

	notifyMu      sync.Mutex
	notifyPending bool
	lastNotify    time.Time

	saveMu    sync.Mutex
	saveTimer *time.Timer
	saveDirty bool

	finals sync.WaitGroup // finalizations in progress (Close waits)

	// notify delivery: one goroutine at a time calls the subscribers
	// (Subscribe's guarantee); notifications meanwhile are coalesced
	delivering, notifyAgain bool
}

// NewManager returns a manager and loads the stored list.
func NewManager(cfg Config) *Manager {
	if cfg.MaxActive <= 0 {
		cfg.MaxActive = DefaultMaxActive
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Space == nil {
		cfg.Space = diskFree
	}
	if cfg.MarkFromWeb == nil {
		cfg.MarkFromWeb = markFromWeb
	}
	m := &Manager{cfg: cfg, slots: make(chan struct{}, cfg.MaxActive), byID: map[int64]*job{},
		reserved: map[string]bool{}, subs: map[int]func(){}, nextID: 1}
	m.load()
	return m
}

var (
	ErrNotFound     = errors.New("download: no such download")
	ErrBusy         = errors.New("download: not possible in the current state")
	ErrExecutable   = errors.New("download: this type of file is never opened by the browser; open it from its folder")
	ErrNeedsConfirm = errors.New("download: this type of file can harm your computer; confirm to open it")
	ErrMissing      = errors.New("download: the file was moved or deleted")
	errTooMany      = errors.New("too many downloads at once")
	errBlockedAuto  = errors.New("automatic downloads are blocked for this site")
	errClosed       = errors.New("download: manager closed")
)

// Subscribe registers fn to be called (on some goroutine, never
// concurrently with itself through this manager) when the list changes;
// progress updates are throttled. It returns a function that
// unsubscribes.
func (m *Manager) Subscribe(fn func()) (cancel func()) {
	m.mu.Lock()
	id := m.nextSub
	m.nextSub++
	m.subs[id] = fn
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		delete(m.subs, id)
		m.mu.Unlock()
	}
}

// notify calls the subscribers now (state changes).
func (m *Manager) notify() {
	m.notifyMu.Lock()
	m.notifyPending = false
	m.lastNotify = m.cfg.Now()
	if m.delivering {
		// another goroutine is calling the subscribers: it calls them
		// once more when done
		m.notifyAgain = true
		m.notifyMu.Unlock()
		return
	}
	m.delivering = true
	m.notifyMu.Unlock()
	for round := 0; ; round++ {
		m.mu.Lock()
		fns := make([]func(), 0, len(m.subs))
		for _, f := range m.subs {
			fns = append(fns, f)
		}
		m.mu.Unlock()
		for _, f := range fns {
			f()
		}
		m.notifyMu.Lock()
		again := m.notifyAgain
		m.notifyAgain = false
		if !again || round >= 64 {
			m.delivering = false
			m.notifyMu.Unlock()
			if again {
				// subscribers that keep changing the list: later
				time.AfterFunc(notifyInterval, m.notify)
			}
			return
		}
		m.notifyMu.Unlock()
	}
}

// notifySoon calls the subscribers at most every notifyInterval
// (progress).
func (m *Manager) notifySoon() {
	m.notifyMu.Lock()
	if m.notifyPending {
		m.notifyMu.Unlock()
		return
	}
	wait := notifyInterval - m.cfg.Now().Sub(m.lastNotify)
	if wait <= 0 {
		m.notifyMu.Unlock()
		m.notify()
		return
	}
	m.notifyPending = true
	m.notifyMu.Unlock()
	time.AfterFunc(wait, m.notify)
}

// List returns the downloads, newest first.
func (m *Manager) List() []Item {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Item, 0, len(m.jobs))
	for i := len(m.jobs) - 1; i >= 0; i-- {
		out = append(out, m.jobs[i].snapshot())
	}
	return out
}

// Get returns one download.
func (m *Manager) Get(id int64) (Item, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.byID[id]
	if j == nil {
		return Item{}, false
	}
	return j.snapshot(), true
}

// ActiveCount reports the downloads in progress (or awaiting a decision).
func (m *Manager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, j := range m.jobs {
		if j.it.State.Active() || j.it.State == StatePaused && j.running {
			n++
		}
	}
	return n
}

// Refresh re-checks whether completed downloads' files still exist (call
// before showing the list; it stats at most maxItems files).
func (m *Manager) Refresh() {
	m.mu.Lock()
	var paths []string
	var js []*job
	for _, j := range m.jobs {
		if j.it.State == StateComplete && j.it.Path != "" {
			paths = append(paths, j.it.Path)
			js = append(js, j)
		}
	}
	m.mu.Unlock()
	missing := make([]bool, len(paths))
	for i, p := range paths {
		_, err := os.Lstat(p)
		missing[i] = err != nil
	}
	changed := false
	m.mu.Lock()
	for i, j := range js {
		if j.it.Missing != missing[i] {
			j.it.Missing = missing[i]
			changed = true
		}
	}
	m.mu.Unlock()
	if changed {
		m.notify()
	}
}

// Close stops every transfer (they can be resumed after a restart, like
// an interrupted download) and writes the list.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	// A private session's list is not kept, so nothing could ever resume
	// or delete its partial files: cancel instead (removes them), like
	// Chromium's off-the-record profile, and drop the partials of failed
	// or paused downloads too.
	private := m.cfg.Private
	stop := stopShutdown
	if private {
		stop = stopCancel
	}
	var running, asking []*job
	var askGens []int
	var drops []func()
	for _, j := range m.jobs {
		if j.running {
			j.stop = stop
			if j.asking {
				// no transfer goroutine to stop: end it here
				j.asking = false
				drops = append(drops, j.dropAsk)
				j.dropAsk = nil
				asking = append(asking, j)
				askGens = append(askGens, j.gen)
				continue
			}
			running = append(running, j)
		}
	}
	m.mu.Unlock()
	for _, d := range drops {
		if d != nil {
			d()
		}
	}
	for i, j := range asking {
		j.end(askGens[i], context.Canceled)
	}
	for _, j := range running {
		j.abortNow()
	}
	// wait (bounded) for the transfers to close their files
	deadline := time.Now().Add(3 * time.Second)
	for _, j := range running {
		select {
		case <-j.doneCh():
		case <-time.After(time.Until(deadline)):
		}
	}
	finalsDone := make(chan struct{})
	go func() { m.finals.Wait(); close(finalsDone) }()
	select {
	case <-finalsDone:
	case <-time.After(time.Until(deadline) + 100*time.Millisecond):
	}
	if private {
		m.mu.Lock()
		var tmps []string
		for _, j := range m.jobs {
			if !j.running && j.tmp != "" && !j.final {
				tmps = append(tmps, j.tmp)
				j.tmp = ""
				m.unreserveLocked(j)
			}
		}
		m.mu.Unlock()
		for _, t := range tmps {
			os.Remove(t)
		}
	}
	m.saveNow()
}

// ForgetTab drops the automatic-download state of a closed tab.
func (m *Manager) ForgetTab(tab any) {
	m.mu.Lock()
	m.lim.forget(tab)
	m.mu.Unlock()
}

// Start starts a download that the manager fetches itself (<a download>
// of an http(s) URL, the "Save link as" of a page). It reports an error
// when the download is refused at once (limits).
func (m *Manager) Start(req Request) error {
	return m.start(req, nil, nil, nil)
}

// StartResponse takes over a response that is to be saved: a navigation
// that turned into a download (st is the rest of its body, closed by the
// manager; abort cancels the underlying request), or a complete body
// (blob:, data:, frame navigations: st nil). The manager owns st and
// abort from now on, also when it returns an error.
func (m *Manager) StartResponse(req Request, resp *netload.Response, st *netload.Stream, abort func()) error {
	if resp == nil {
		if st != nil {
			st.Close()
		}
		if abort != nil {
			abort()
		}
		return errors.New("download: no response")
	}
	return m.start(req, resp, st, abort)
}

func (m *Manager) start(req Request, resp *netload.Response, st *netload.Stream, abort func()) error {
	drop := func() {
		if st != nil {
			st.Close()
		}
		if abort != nil {
			abort()
		}
	}
	if req.URL == nil && resp != nil {
		req.URL = resp.URL
	}
	if req.URL == nil {
		drop()
		return errors.New("download: no URL")
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		drop()
		return errClosed
	}
	live := 0
	for _, j := range m.jobs {
		if j.running || j.it.State == StateInProgress {
			live++
		}
	}
	if live >= maxLive {
		m.mu.Unlock()
		drop()
		return errTooMany
	}
	decision := limitAllow
	key, origin, remember := limiterKey(&req)
	store := req.Permissions
	if store == nil {
		store = m.cfg.Permissions
	}
	if !remember {
		store = nil // no web origin: this tab only, never kept for a site
	}
	if !req.UserInitiated {
		if !remember {
			key = m.lim.tabKey(req.Tab)
		}
		free := m.cfg.OneFreeDownload != nil && m.cfg.OneFreeDownload()
		decision = m.lim.check(req.Tab, req.Activation, m.cfg.Now(), key, AutoDownloadDecision(store, key), free)
	}
	if decision == limitBlock {
		m.mu.Unlock()
		drop()
		return errBlockedAuto
	}
	j := m.newJobLocked(req)
	if resp != nil {
		j.it.URL = redactForDisplay(resp.URL)
		j.it.MIME = resp.ContentType
	}
	j.running = true
	j.done = make(chan struct{})
	j.gen++
	gen := j.gen
	ctx, cancel := context.WithCancel(context.Background())
	j.cancel = cancel
	j.abortReq = abort
	if decision == limitAsk {
		j.it.Waiting = "Waiting for permission to download files automatically"
		j.asking, j.dropAsk = true, drop
	}
	snap := j.snapshot()
	m.mu.Unlock()
	if decision == limitAsk {
		m.askPermission(req.Tab, key, origin, store, func(ok bool) {
			m.mu.Lock()
			if !j.asking || j.gen != gen {
				// cancelled (or the manager closed) while asking
				m.mu.Unlock()
				return
			}
			j.asking, j.dropAsk = false, nil
			if ok {
				j.it.Waiting = ""
			}
			m.mu.Unlock()
			if !ok {
				drop()
				m.removeDenied(j, cancel)
				return
			}
			go j.transfer(ctx, gen, resp, st)
		})
	} else {
		go j.transfer(ctx, gen, resp, st)
	}
	if m.cfg.OnStart != nil {
		m.cfg.OnStart(snap)
	}
	m.notify()
	return nil
}

// askPermission asks once per key and store at a time (concurrent
// requests share the answer); origin is the site the prompt names. The
// user's answer is kept in store (the profile), or for the session when
// store is nil.
func (m *Manager) askPermission(tab any, key, origin string, store *profile.PrefStore, reply func(bool)) {
	waitKey := key
	if store != nil {
		waitKey += "\x00" + fmt.Sprintf("%p", store)
	}
	m.mu.Lock()
	first := m.lim.addWaiter(waitKey, reply)
	m.mu.Unlock()
	if !first {
		return
	}
	decide := func(ok, user bool) {
		if user && store != nil {
			v := profile.ToggleBlock
			if ok {
				v = profile.ToggleAllow
			}
			_ = SetAutoDownloadDecision(store, key, v)
		}
		m.mu.Lock()
		ws := m.lim.answer(waitKey, key, ok, user && store == nil)
		m.mu.Unlock()
		for _, w := range ws {
			w(ok)
		}
	}
	var once sync.Once
	switch {
	case m.cfg.AskTabPermission != nil:
		m.cfg.AskTabPermission(tab, origin, func(ok, user bool) { once.Do(func() { decide(ok, user) }) })
	case m.cfg.AskPermission != nil:
		m.cfg.AskPermission(origin, func(ok bool) { once.Do(func() { decide(ok, true) }) })
	default:
		go decide(false, false)
	}
}

// removeDenied drops a download the user refused (multiple downloads):
// it never appears in the list, as in Chromium.
func (m *Manager) removeDenied(j *job, cancel context.CancelFunc) {
	cancel()
	m.mu.Lock()
	j.running = false
	if j.done != nil {
		close(j.done)
		j.done = nil
	}
	m.removeLocked(j)
	m.mu.Unlock()
	m.notify()
}

func (m *Manager) newJobLocked(req Request) *job {
	j := &job{m: m, req: req}
	j.it.ID = m.nextID
	m.nextID++
	j.it.URL = redactForDisplay(req.URL)
	j.it.Referrer = sentReferrer(&req)
	j.it.Total = -1
	j.it.Start = m.cfg.Now()
	j.it.State = StateInProgress
	j.it.Waiting = "Starting"
	m.jobs = append(m.jobs, j)
	m.byID[j.it.ID] = j
	m.pruneLocked()
	return j
}

// pruneLocked drops the oldest finished entries beyond maxItems.
func (m *Manager) pruneLocked() {
	for len(m.jobs) > maxItems {
		idx := -1
		for i, j := range m.jobs {
			if !j.running && !j.it.State.Active() {
				idx = i
				break
			}
		}
		if idx < 0 {
			return
		}
		m.removeLocked(m.jobs[idx])
	}
}

func (m *Manager) removeLocked(j *job) {
	for i, x := range m.jobs {
		if x == j {
			m.jobs = append(m.jobs[:i], m.jobs[i+1:]...)
			break
		}
	}
	delete(m.byID, j.it.ID)
	m.unreserveLocked(j)
}

// Pause stops reading a running download (the connection is kept as
// long as the server allows; Resume continues it, with a Range request
// if the connection was lost).
func (m *Manager) Pause(id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.byID[id]
	if j == nil {
		return ErrNotFound
	}
	if !j.running || j.it.State != StateInProgress || j.paused || j.asking {
		return ErrBusy
	}
	j.paused = true
	j.it.State = StatePaused
	j.it.Speed = 0
	go m.notify()
	return nil
}

// Resume continues a paused download, or resumes/restarts an
// interrupted one (Retry).
func (m *Manager) Resume(id int64) error {
	m.mu.Lock()
	j := m.byID[id]
	if j == nil {
		m.mu.Unlock()
		return ErrNotFound
	}
	if j.running && j.paused {
		j.paused = false
		j.it.State = StateInProgress
		if j.resumeCh != nil {
			close(j.resumeCh)
			j.resumeCh = nil
		}
		m.mu.Unlock()
		m.notify()
		return nil
	}
	m.mu.Unlock()
	return m.Retry(id)
}

// Retry restarts a failed, cancelled or interrupted download: it resumes
// from the partial file when the server supports byte ranges and the
// file did not change, else it starts over. POST downloads cannot be
// retried.
func (m *Manager) Retry(id int64) error {
	m.mu.Lock()
	j := m.byID[id]
	if j == nil {
		m.mu.Unlock()
		return ErrNotFound
	}
	if m.closed || j.running || !j.retryable() {
		m.mu.Unlock()
		return ErrBusy
	}
	if j.it.State == StateCancelled || j.tmp == "" {
		j.it.Received = 0
	}
	j.it.State = StateInProgress
	j.it.Err = ""
	j.it.End = time.Time{}
	j.it.Missing = false
	j.stop = stopNone
	j.paused = false
	j.autoResumes = 0
	j.running = true
	j.done = make(chan struct{})
	j.gen++
	gen := j.gen
	ctx, cancel := context.WithCancel(context.Background())
	j.cancel = cancel
	j.abortReq = nil
	m.mu.Unlock()
	go j.transfer(ctx, gen, nil, nil)
	m.notify()
	return nil
}

// Cancel cancels a download and removes its partial file (Discard for a
// download with a warning).
func (m *Manager) Cancel(id int64) error {
	m.mu.Lock()
	j := m.byID[id]
	if j == nil {
		m.mu.Unlock()
		return ErrNotFound
	}
	if j.running && j.asking {
		// waiting for the multiple-downloads permission: no transfer
		// goroutine yet, end it here
		j.asking = false
		drop := j.dropAsk
		j.dropAsk = nil
		j.stop = stopCancel
		gen := j.gen
		m.mu.Unlock()
		if drop != nil {
			drop()
		}
		j.abortNow()
		j.end(gen, context.Canceled)
		return nil
	}
	if j.running {
		j.stop = stopCancel
		m.mu.Unlock()
		j.abortNow()
		return nil
	}
	if j.final {
		m.mu.Unlock()
		return ErrBusy // being moved to its final name (Keep)
	}
	switch j.it.State {
	case StatePaused, StateFailed, StateWarning:
	default:
		m.mu.Unlock()
		return ErrBusy
	}
	tmp := j.tmp
	j.tmp = ""
	j.it.State = StateCancelled
	j.it.Received = 0
	j.it.End = m.cfg.Now()
	j.it.Err = ""
	m.unreserveLocked(j)
	m.mu.Unlock()
	if tmp != "" {
		os.Remove(tmp)
	}
	m.changed()
	return nil
}

// Discard is Cancel for a download with a warning.
func (m *Manager) Discard(id int64) error { return m.Cancel(id) }

// Keep accepts a download with a warning (dangerous file type, insecure
// download): it completes once transferred.
func (m *Manager) Keep(id int64) error {
	m.mu.Lock()
	j := m.byID[id]
	if j == nil {
		m.mu.Unlock()
		return ErrNotFound
	}
	if j.it.Warning == WarnNone || j.kept || j.final || !j.running && j.it.State != StateWarning {
		m.mu.Unlock()
		return ErrBusy // (already discarded, cancelled or failed)
	}
	j.kept = true
	finish := !j.running && j.it.State == StateWarning && j.claimFinalLocked()
	m.mu.Unlock()
	if finish {
		j.finishClaimed()
	}
	m.changed() // persisted: a kept download stays kept after a restart
	return nil
}

// Remove removes a finished download from the list (the file stays).
func (m *Manager) Remove(id int64) error {
	m.mu.Lock()
	j := m.byID[id]
	if j == nil {
		m.mu.Unlock()
		return ErrNotFound
	}
	if j.running || j.final || j.it.State.Active() || j.it.State == StateWarning || j.it.State == StatePaused {
		m.mu.Unlock()
		return ErrBusy
	}
	tmp := j.tmp
	m.removeLocked(j)
	m.mu.Unlock()
	if tmp != "" {
		os.Remove(tmp) // a failed download's partial file
	}
	m.changed()
	return nil
}

// ClearHistory removes every finished download from the list.
func (m *Manager) ClearHistory() {
	m.mu.Lock()
	var tmps []string
	for _, j := range append([]*job(nil), m.jobs...) {
		if j.running || j.final || j.it.State.Active() || j.it.State == StateWarning || j.it.State == StatePaused {
			continue
		}
		if j.tmp != "" {
			tmps = append(tmps, j.tmp)
		}
		m.removeLocked(j)
	}
	m.mu.Unlock()
	for _, t := range tmps {
		os.Remove(t)
	}
	m.changed()
}

// Path returns the file of a completed download (for "open" / "show in
// folder").
func (m *Manager) completedPath(id int64) (string, *job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.byID[id]
	if j == nil {
		return "", nil, ErrNotFound
	}
	if j.it.State != StateComplete || j.it.Path == "" {
		return "", nil, ErrBusy
	}
	return j.it.Path, j, nil
}

// ShowInFolder opens the OS file manager on a completed download's
// folder (it may block for a few seconds: call it off the UI goroutine).
func (m *Manager) ShowInFolder(id int64) error {
	p, _, err := m.completedPath(id)
	if err != nil {
		return err
	}
	if _, err := os.Lstat(p); err != nil {
		return ErrMissing
	}
	return showInFolder(p)
}

// Open opens a completed download with the OS default handler, never
// itself and never for executable types (ErrExecutable): by name,
// declared type or content (DangerOfContent). Other dangerous
// types need confirmed (ErrNeedsConfirm). It may block for a few seconds.
func (m *Manager) Open(id int64, confirmed bool) error {
	p, j, err := m.completedPath(id)
	if err != nil {
		return err
	}
	m.mu.Lock()
	declared, execContent := j.it.MIME, j.execContent
	m.mu.Unlock()
	name := filepath.Base(p)
	if IsExecutable(name) || execContent || executableMIMEs[normalizeMIME(declared)] {
		return ErrExecutable
	}
	if DangerOf(name) != DangerNone && !confirmed {
		return ErrNeedsConfirm
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return ErrMissing
	}
	if !fi.Mode().IsRegular() {
		return ErrMissing
	}
	// the file may have changed since it was downloaded: look at what is
	// there now (fable-sec3 DL-3: the OS may pick the handler from the
	// content)
	if executableMagic(name, fileHead(p)) {
		return ErrExecutable
	}
	return openFile(p)
}

// AddFile records a file the browser itself saved (a printed PDF) as a
// completed download, so it shows in the list with open / show in
// folder. The file must be inside an allowed directory.
func (m *Manager) AddFile(path string, size int64, mime string) error {
	if !filepath.IsAbs(path) || len(path) > 4096 {
		return ErrNotFound
	}
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		return ErrMissing
	}
	if err := m.DirAllowed(filepath.Dir(path)); err != nil {
		return err
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errClosed
	}
	j := m.newJobLocked(Request{})
	j.it.Name = filepath.Base(path)
	j.it.Path = path
	j.it.MIME = mime
	j.it.Received, j.it.Total = size, size
	j.it.State = StateComplete
	j.it.Waiting = ""
	j.it.End = j.it.Start
	m.mu.Unlock()
	m.changed()
	return nil
}

// changed notifies and schedules a save.
func (m *Manager) changed() {
	m.scheduleSave()
	m.notify()
}

// webOrigin returns the serialized http(s) origin of u (a blob: URL has
// its creator's origin), "" for anything else.
func webOrigin(u *url.URL) string {
	if u == nil {
		return ""
	}
	return webOriginString(netload.Origin(u))
}

func webOriginString(o string) string {
	if strings.HasPrefix(o, "http://") || strings.HasPrefix(o, "https://") {
		return o
	}
	return ""
}

// initiatorOrigin is the http(s) origin of the document that started req
// ("" when unknown or opaque).
func initiatorOrigin(req *Request) string {
	if req.InitiatorOrigin != "" {
		return webOriginString(req.InitiatorOrigin)
	}
	return webOrigin(req.Initiator)
}

// limiterKey returns the key of the automatic-download permission for
// req and the site the prompt names. Like Chromium's
// DownloadRequestLimiter it is the initiator's origin; an opaque or
// unknown initiator (a sandboxed frame, a data: document, a reload)
// falls back to the tab's top-level origin. When neither is a web
// origin (a data: or about:blank top level) remember is false: the
// answer applies to this tab only and is never kept for a site, so one
// Allow cannot cover every page whose URL has the same scheme.
func limiterKey(req *Request) (key, origin string, remember bool) {
	if o := initiatorOrigin(req); o != "" {
		return o, o, true
	}
	if o := webOrigin(req.TopLevel); o != "" {
		return o, o, true
	}
	u := req.TopLevel
	if u == nil {
		u = req.Initiator
	}
	origin = "this page"
	if u != nil && u.Scheme != "" {
		origin = "a " + strings.ToLower(u.Scheme) + ": page"
	}
	return "", origin, false
}

// sentReferrer is the referrer recorded for a download (the list, and
// the file's mark of the web): the Referer the request carries under the
// link's referrer policy, as Chromium records the request's referrer,
// not the initiating page's full URL (fable-sec3 DL-5).
func sentReferrer(req *Request) string {
	if req.NoReferrer || req.Initiator == nil || req.URL == nil {
		return ""
	}
	r := netload.ReferrerFor(req.ReferrerPolicy, req.Initiator, req.URL)
	if r == "" {
		return ""
	}
	u, err := url.Parse(r)
	if err != nil {
		return ""
	}
	return redactForDisplay(u)
}

// redactForDisplay returns u without credentials and fragment, bounded.
func redactForDisplay(u *url.URL) string {
	if u == nil {
		return ""
	}
	c := *u
	c.User = nil
	c.Fragment, c.RawFragment = "", ""
	s := c.String()
	if strings.HasPrefix(s, "data:") && len(s) > 64 {
		s = s[:64] + "…"
	}
	if len(s) > 2048 {
		s = s[:2048]
	}
	return s
}

// sortedIDs is used by tests.
func (m *Manager) sortedIDs() []int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]int64, 0, len(m.byID))
	for id := range m.byID {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(a, b int) bool { return ids[a] < ids[b] })
	return ids
}
