package download

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"browser/netload"
)

// stopReason is why a running transfer was told to stop.
type stopReason int

const (
	stopNone stopReason = iota
	stopCancel
	stopShutdown
)

// job is one download. Fields are guarded by m.mu unless noted.
type job struct {
	m   *Manager
	req Request
	it  Item

	running  bool          // a transfer goroutine owns the download
	done     chan struct{} // closed when that goroutine ends
	gen      int           // transfer generation (a stale goroutine's updates are ignored)
	cancel   context.CancelFunc
	abortReq func() // aborts a handed-over navigation request (nil: none)
	stop     stopReason
	paused   bool
	resumeCh chan struct{} // closed by Resume while paused

	dir       string // canonical target directory
	tmp       string // partial file ("" none)
	overwrite bool   // the user chose to replace an existing file
	kept      bool   // the user accepted the warning
	final     bool   // finalize in progress or done
	// asking: waiting for the multiple-downloads permission, no transfer
	// goroutine yet; dropAsk releases the handed-over response
	asking  bool
	dropAsk func()
	// execContent: the declared type or the content is a program
	// (DangerOfContent), whatever the name says
	execContent bool

	etag, lastMod string
	resumable     bool // byte ranges + validator + GET + known length
	autoResumes   int

	// speed meter
	rateAt    time.Time
	rateBytes int64
	lastSave  time.Time
}

func (j *job) snapshot() Item {
	it := j.it
	it.CanPause = j.running && it.State == StateInProgress && !j.paused && it.Waiting == ""
	it.CanResume = it.State == StatePaused || it.State == StateFailed && j.retryable() && j.tmp != "" && j.resumable
	it.CanRetry = !j.running && (it.State == StateFailed || it.State == StateCancelled) && j.retryable()
	it.Executable = it.Name != "" && IsExecutable(it.Name) || j.execContent
	it.Kept = j.kept
	return it
}

// retryable: the request can be sent again (GET, a URL we can fetch).
func (j *job) retryable() bool {
	if j.req.method() != "GET" || j.req.URL == nil {
		return false
	}
	switch strings.ToLower(j.req.URL.Scheme) {
	case "http", "https", "data", "blob", "file":
		return true
	}
	return false
}

func (j *job) doneCh() <-chan struct{} {
	j.m.mu.Lock()
	defer j.m.mu.Unlock()
	if j.done == nil {
		c := make(chan struct{})
		close(c)
		return c
	}
	return j.done
}

// abortNow cancels the running transfer's request (any goroutine).
func (j *job) abortNow() {
	j.m.mu.Lock()
	cancel, abort := j.cancel, j.abortReq
	if j.resumeCh != nil {
		close(j.resumeCh)
		j.resumeCh = nil
	}
	j.m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if abort != nil {
		abort()
	}
}

// Transfer errors.
var (
	errNetwork   = errors.New("Network error")
	errTruncated = errors.New("Network error (incomplete file)")
	errStalled   = errors.New("Network error (no data received)")
	errDiskFull  = errors.New("Disk full")
	errNoFolder  = errors.New("No download folder")
	errProtected = errors.New("Not allowed to save in the browser profile folder")
	errRestart   = errors.New("restart")
	errTimedOut  = errors.New("Network error (timed out)")
)

type httpError int

func (e httpError) Error() string {
	switch {
	case e == 401 || e == 407:
		return "Needs authorization"
	case e == 403:
		return "Forbidden"
	case e == 404 || e == 410:
		return "No file"
	case e >= 500:
		return "Server problem (HTTP " + strconv.Itoa(int(e)) + ")"
	}
	return "Server error (HTTP " + strconv.Itoa(int(e)) + ")"
}

// transientErr reports errors worth an automatic resumption.
func transientErr(err error) bool {
	return errors.Is(err, errNetwork) || errors.Is(err, errTruncated) || errors.Is(err, errStalled) || errors.Is(err, errTimedOut)
}

// transfer runs the download (its own goroutine) until it completes,
// fails or is stopped. resp/st are a handed-over response (first run).
func (j *job) transfer(ctx context.Context, gen int, resp *netload.Response, st *netload.Stream) {
	m := j.m
	defer func() {
		if r := recover(); r != nil {
			if st != nil {
				st.Close()
			}
			j.end(gen, fmt.Errorf("Internal error: %v", r))
		}
	}()
	// a free transfer slot
	select {
	case m.slots <- struct{}{}:
	default:
		j.setWaiting(gen, "Queued")
		select {
		case m.slots <- struct{}{}:
		case <-ctx.Done():
			if st != nil {
				st.Close()
			}
			j.end(gen, context.Canceled)
			return
		}
	}
	defer func() { <-m.slots }()
	j.setWaiting(gen, "")
	for attempt := 0; ; attempt++ {
		err := j.attempt(ctx, gen, resp, st)
		resp, st = nil, nil
		if err == nil && ctx.Err() != nil {
			err = context.Canceled // cancelled meanwhile: never completes
		}
		if err == nil {
			j.complete(gen)
			return
		}
		if errors.Is(err, errRestart) && attempt < maxAutoResume {
			j.resetPartial(gen)
			continue
		}
		m.mu.Lock()
		stop := j.stop
		canResume := j.resumable && j.retryable()
		if stop == stopNone && transientErr(err) && canResume && !m.closed && j.paused {
			// the connection of a paused download dropped: continue (with
			// a Range request) only once the user resumes
			m.mu.Unlock()
			if wait := j.pauseWait(gen); wait != nil {
				select {
				case <-wait:
				case <-ctx.Done():
					j.end(gen, ctx.Err())
					return
				}
			}
			continue
		}
		if stop == stopNone && transientErr(err) && canResume && j.autoResumes < maxAutoResume && !m.closed {
			j.autoResumes++
			wait := time.Duration(1<<j.autoResumes) * 500 * time.Millisecond
			m.mu.Unlock()
			select {
			case <-time.After(wait):
				continue
			case <-ctx.Done():
				j.end(gen, ctx.Err())
				return
			}
		}
		m.mu.Unlock()
		j.end(gen, err)
		return
	}
}

func (j *job) setWaiting(gen int, s string) {
	j.m.mu.Lock()
	changed := j.gen == gen && j.it.Waiting != s
	if changed {
		j.it.Waiting = s
	}
	j.m.mu.Unlock()
	if changed {
		j.m.notify()
	}
}

// resetPartial forgets the partial file's contents (start over).
func (j *job) resetPartial(gen int) {
	j.m.mu.Lock()
	if j.gen == gen {
		j.it.Received = 0
		j.etag, j.lastMod, j.resumable = "", "", false
	}
	j.m.mu.Unlock()
}

// attempt performs one exchange (the handed-over response, or a fetch
// from the current offset) and writes the body.
func (j *job) attempt(ctx context.Context, gen int, resp *netload.Response, st *netload.Stream) (err error) {
	m := j.m
	reqCtx, reqCancel := context.WithCancel(ctx)
	defer reqCancel()
	m.mu.Lock()
	offset := int64(0)
	tmp0 := j.tmp
	if tmp0 != "" {
		offset = j.it.Received
	}
	abortReq := j.abortReq
	m.mu.Unlock()
	if tmp0 != "" && offset > 0 {
		// continue from what is really on disk: the record may be ahead
		// of the file (crash before a flush, truncated or deleted file)
		if fi, err := os.Lstat(tmp0); err != nil || !fi.Mode().IsRegular() {
			offset = 0
		} else if fi.Size() < offset {
			offset = fi.Size()
		}
	}
	handover := resp != nil
	if !handover {
		resp, st, err = j.fetch(reqCtx, offset)
		if err != nil {
			if ctx.Err() != nil {
				return context.Canceled
			}
			return fmt.Errorf("%w: %v", errNetwork, err)
		}
	} else if st != nil && !st.ContinueAsDownload(maxDownloadBytes) {
		st.Close()
		return errTimedOut
	}
	defer func() {
		if st != nil {
			st.Close()
		}
		if handover && abortReq != nil {
			abortReq() // release the navigation's request context
			m.mu.Lock()
			if j.abortReq != nil {
				j.abortReq = nil
			}
			m.mu.Unlock()
		}
	}()
	// statuses (non-HTTP responses have status 200)
	partial := false
	switch {
	case offset > 0 && resp.Status == http.StatusPartialContent:
		start, _, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != offset {
			return errRestart
		}
		partial = true
	case offset > 0 && resp.Status == http.StatusRequestedRangeNotSatisfiable:
		m.mu.Lock()
		whole := j.it.Total >= 0 && offset == j.it.Total
		m.mu.Unlock()
		if whole {
			return nil
		}
		return errRestart
	case resp.Status < 200 || resp.Status > 299:
		return httpError(resp.Status)
	}
	if !partial {
		offset = 0
	}
	if err := j.prepareTarget(reqCtx, gen, resp); err != nil {
		return err
	}
	// validators and size
	total := int64(-1)
	if partial {
		if _, t, ok := parseContentRange(resp.Header.Get("Content-Range")); ok {
			total = t
		}
	} else if cl := resp.Header.Get("Content-Length"); cl != "" {
		// netload drops Content-Length when it decodes a Content-Encoding:
		// a remaining one is the length of the body we write
		if n, err := strconv.ParseInt(strings.TrimSpace(cl), 10, 64); err == nil && n >= 0 {
			total = n
		}
	}
	if st == nil && !partial {
		if total > int64(len(resp.Body)) {
			return errTruncated // the connection closed before Content-Length bytes
		}
		total = int64(len(resp.Body)) // a complete body
	}
	m.mu.Lock()
	if !partial {
		j.etag, j.lastMod = strongETag(resp.Header.Get("ETag")), resp.Header.Get("Last-Modified")
		ranges := strings.Contains(strings.ToLower(resp.Header.Get("Accept-Ranges")), "bytes")
		web := resp.URL != nil && (resp.URL.Scheme == "http" || resp.URL.Scheme == "https")
		j.resumable = web && ranges && (j.etag != "" || j.lastMod != "") && total >= 0
	}
	j.it.Total = total
	j.it.MIME = resp.ContentType
	j.it.URL = redactForDisplay(resp.URL)
	tmp := j.tmp
	m.mu.Unlock()
	// disk space
	if total > 0 {
		if free, ok := m.cfg.Space(j.dir); ok && free-minFreeBytes < total-offset {
			return errDiskFull
		}
	}
	f, err := openPartial(tmp, offset)
	if err != nil {
		return fileErr(err)
	}
	defer func() {
		if cerr := f.Close(); err == nil && cerr != nil {
			err = fileErr(cerr)
		}
	}()
	m.mu.Lock()
	j.it.Received = offset
	j.rateAt, j.rateBytes = m.cfg.Now(), offset
	m.mu.Unlock()

	// stall watchdog: abort the request when nothing arrives
	var stalled atomic.Bool
	abort := func() {
		reqCancel()
		if handover && abortReq != nil {
			abortReq()
		}
	}
	watchdog := time.AfterFunc(stallTimeout, func() { stalled.Store(true); abort() })
	defer watchdog.Stop()

	written := offset
	sinceCheck := int64(0)
	write := func(b []byte) error {
		if len(b) == 0 {
			return nil
		}
		if _, err := f.Write(b); err != nil {
			return fileErr(err)
		}
		written += int64(len(b))
		sinceCheck += int64(len(b))
		if total >= 0 && written > total {
			return errTruncated // more than announced: corrupt range or a lying server
		}
		if sinceCheck >= 64<<20 {
			sinceCheck = 0
			if free, ok := m.cfg.Space(j.dir); ok && free < minFreeBytes {
				return errDiskFull
			}
		}
		j.progress(gen, written)
		return nil
	}
	if err := write(resp.Body); err != nil {
		return err
	}
	for st != nil {
		// pause: stop reading (the connection stays open as long as the
		// server allows)
		if wait := j.pauseWait(gen); wait != nil {
			watchdog.Stop()
			select {
			case <-wait:
			case <-ctx.Done():
				return context.Canceled
			}
			watchdog.Reset(stallTimeout)
		}
		b, rerr := st.Next()
		if werr := write(b); werr != nil {
			return werr
		}
		if len(b) > 0 {
			watchdog.Reset(stallTimeout)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			switch {
			case ctx.Err() != nil:
				return context.Canceled
			case stalled.Load():
				return errStalled
			case errors.Is(rerr, io.ErrUnexpectedEOF):
				return errTruncated
			case errors.Is(rerr, context.DeadlineExceeded):
				return errTimedOut
			case errors.Is(rerr, netload.ErrDecompressionBomb), errors.Is(rerr, netload.ErrTooLarge):
				return fmt.Errorf("File too large: %v", rerr)
			}
			return fmt.Errorf("%w: %v", errNetwork, rerr)
		}
	}
	if total >= 0 && written != total {
		return errTruncated
	}
	m.mu.Lock()
	j.it.Total = written
	m.mu.Unlock()
	return nil
}

// pauseWait returns a channel to wait on while the download is paused.
func (j *job) pauseWait(gen int) <-chan struct{} {
	j.m.mu.Lock()
	defer j.m.mu.Unlock()
	if !j.paused || j.gen != gen || j.stop != stopNone {
		return nil
	}
	if j.resumeCh == nil {
		j.resumeCh = make(chan struct{})
	}
	return j.resumeCh
}

// progress records bytes written.
func (j *job) progress(gen int, n int64) {
	m := j.m
	now := m.cfg.Now()
	save := false
	m.mu.Lock()
	if j.gen != gen {
		m.mu.Unlock()
		return
	}
	j.it.Received = n
	if dt := now.Sub(j.rateAt); dt >= 500*time.Millisecond {
		inst := float64(n-j.rateBytes) / dt.Seconds()
		if j.it.Speed == 0 {
			j.it.Speed = inst
		} else {
			j.it.Speed = 0.6*j.it.Speed + 0.4*inst
		}
		j.rateAt, j.rateBytes = now, n
	}
	if now.Sub(j.lastSave) > 10*time.Second {
		j.lastSave = now
		save = true
	}
	m.mu.Unlock()
	if save {
		m.scheduleSave()
	}
	m.notifySoon()
}

// fetch requests the download from offset (Range + If-Range when the
// partial file can be continued).
func (j *job) fetch(ctx context.Context, offset int64) (*netload.Response, *netload.Stream, error) {
	r := j.req
	l := j.m.cfg.Loader
	if r.Loader != nil {
		l = r.Loader // the initiating tab's profile (Request.Loader)
	}
	if l == nil {
		return nil, nil, errors.New("no loader")
	}
	dest := netload.DestDocument
	if r.Frame {
		dest = netload.DestIframe // cookie context of the frame, not of a top-level navigation
	}
	nreq := netload.Request{URL: r.URL, Method: r.method(), Body: r.Body, Dest: dest,
		Initiator: r.Initiator, TopLevel: r.TopLevel, ReferrerPolicy: r.ReferrerPolicy, NoReferrer: r.NoReferrer,
		InitiatorAddressSpace: r.InitiatorAddressSpace, Download: true, MaxBodySize: maxDownloadBytes,
		CrossSiteAncestor: r.CrossSiteAncestor}
	h := http.Header{}
	if r.ContentType != "" {
		h.Set("Content-Type", r.ContentType)
	}
	j.m.mu.Lock()
	if offset > 0 && j.resumable {
		h.Set("Range", "bytes="+strconv.FormatInt(offset, 10)+"-")
		if j.etag != "" {
			h.Set("If-Range", j.etag)
		} else {
			h.Set("If-Range", j.lastMod)
		}
	}
	j.m.mu.Unlock()
	if len(h) > 0 {
		nreq.Header = h
	}
	return l.FetchStream(ctx, nreq)
}

// complete handles the end of a successful transfer.
func (j *job) complete(gen int) {
	m := j.m
	// the content decides too (DangerOfContent): a streamed download had
	// no body yet when it was named
	m.mu.Lock()
	tmp, name, sniff := j.tmp, j.it.Name, (j.it.Warning == WarnNone || j.it.Warning == WarnInsecure) && !j.kept && !j.execContent
	m.mu.Unlock()
	var head []byte
	if sniff && tmp != "" {
		head = fileHead(tmp)
	}
	m.mu.Lock()
	if j.gen != gen {
		m.mu.Unlock()
		return
	}
	if sniff && (j.it.Warning == WarnNone || j.it.Warning == WarnInsecure) && !j.kept && DangerOfContent(name, "", head) != DangerNone {
		j.execContent = true
		j.it.Warning = WarnDangerous
	}
	j.running = false
	j.it.Speed = 0
	j.it.Waiting = ""
	j.cancel, j.abortReq = nil, nil
	done := j.done
	j.done = nil
	needDecision := j.it.Warning != WarnNone && !j.kept
	if needDecision {
		j.it.State = StateWarning
	}
	// claim the finalization before unlocking: Remove, ClearHistory,
	// Cancel/Discard and Keep must not act on it meanwhile
	claimed := !needDecision && j.claimFinalLocked()
	m.mu.Unlock()
	if claimed {
		j.finishClaimed()
	}
	if done != nil {
		close(done)
	}
	m.changed()
}

// end records a stopped or failed transfer.
func (j *job) end(gen int, err error) {
	m := j.m
	m.mu.Lock()
	if j.gen != gen {
		m.mu.Unlock()
		return
	}
	j.running = false
	j.paused = false
	j.it.Speed = 0
	j.it.Waiting = ""
	j.cancel, j.abortReq = nil, nil
	done := j.done
	j.done = nil
	var remove string
	switch {
	case j.stop == stopCancel:
		j.it.State = StateCancelled
		j.it.Err = ""
		remove, j.tmp = j.tmp, ""
		j.it.Received = 0
		m.unreserveLocked(j)
	case j.stop == stopShutdown:
		j.it.State = StateFailed
		j.it.Err = "Interrupted"
	default:
		j.it.State = StateFailed
		if err == nil {
			err = errNetwork
		}
		j.it.Err = shortErr(err)
		if !(j.resumable && j.retryable()) {
			remove, j.tmp = j.tmp, ""
			j.it.Received = 0
		}
	}
	j.stop = stopNone
	j.it.End = m.cfg.Now()
	m.mu.Unlock()
	if remove != "" {
		os.Remove(remove)
	}
	if done != nil {
		close(done)
	}
	m.changed()
}

func shortErr(err error) string {
	s := err.Error()
	if errors.Is(err, context.Canceled) {
		s = "Canceled"
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// finalize moves the finished partial file to its name and marks it as
// coming from the web.
func (j *job) finalize() {
	j.m.mu.Lock()
	claimed := j.claimFinalLocked()
	j.m.mu.Unlock()
	if claimed {
		j.finishClaimed()
	}
}

// claimFinalLocked marks the finalization as in progress (m.mu held);
// false if there is nothing to finalize or it is already running.
func (j *job) claimFinalLocked() bool {
	if j.final || j.tmp == "" {
		return false
	}
	j.final = true
	j.m.finals.Add(1)
	return true
}

// finishClaimed is finalize after claimFinalLocked.
func (j *job) finishClaimed() {
	m := j.m
	defer m.finals.Done()
	m.mu.Lock()
	tmp, dir, name, overwrite := j.tmp, j.dir, j.it.Name, j.overwrite
	src, ref, private := j.it.URL, j.it.Referrer, m.cfg.Private
	m.mu.Unlock()
	if private || !webURL(src) {
		src, ref = "", ""
	}
	if !webURL(ref) {
		ref = ""
	}
	final, err := m.finishFile(tmp, dir, name, overwrite, j)
	if err == nil {
		// Mark the completed file before exposing StateComplete so callers
		// cannot open it ahead of Mark-of-the-Web metadata.
		_ = m.cfg.MarkFromWeb(final, src, ref)
	}
	m.mu.Lock()
	j.final = false
	if err != nil {
		j.it.State = StateFailed
		j.it.Err = shortErr(fileErr(err))
		j.it.End = m.cfg.Now()
		m.mu.Unlock()
		return
	}
	j.tmp = ""
	j.it.Path = final
	j.it.Name = filepath.Base(final)
	j.it.State = StateComplete
	j.it.Err = ""
	j.it.End = m.cfg.Now()
	m.unreserveLocked(j)
	m.mu.Unlock()
}

func webURL(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// fileErr maps file system errors to messages.
func fileErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.ENOSPC):
		return errDiskFull
	case errors.Is(err, os.ErrPermission):
		return errors.New("Insufficient permissions")
	case errors.Is(err, syscall.ENAMETOOLONG):
		return errors.New("Path too long")
	case errors.Is(err, errDiskFull), errors.Is(err, errProtected), errors.Is(err, errNoFolder):
		return err
	}
	var pe *os.PathError
	if errors.As(err, &pe) {
		return errors.New("File error: " + pe.Err.Error())
	}
	return err
}

// strongETag returns a strong entity tag ("" for weak or malformed tags,
// which cannot validate a range request).
func strongETag(s string) string {
	s = strings.TrimSpace(s)
	if len(s) < 2 || len(s) > 256 || s[0] != '"' || s[len(s)-1] != '"' {
		return ""
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] == 0x7f {
			return ""
		}
	}
	return s
}

// parseContentRange parses "bytes start-end/total" (total -1 for "*").
func parseContentRange(s string) (start, total int64, ok bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(strings.ToLower(s), "bytes ") || len(s) > 128 {
		return 0, 0, false
	}
	s = strings.TrimSpace(s[6:])
	dash := strings.IndexByte(s, '-')
	slash := strings.IndexByte(s, '/')
	if dash <= 0 || slash < dash {
		return 0, 0, false
	}
	a, err1 := strconv.ParseInt(s[:dash], 10, 64)
	b, err2 := strconv.ParseInt(s[dash+1:slash], 10, 64)
	if err1 != nil || err2 != nil || a < 0 || b < a {
		return 0, 0, false
	}
	total = -1
	if t := s[slash+1:]; t != "*" {
		n, err := strconv.ParseInt(t, 10, 64)
		if err != nil || n <= b {
			return 0, 0, false
		}
		total = n
	}
	return a, total, true
}
