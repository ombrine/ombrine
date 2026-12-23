package download

import (
	"encoding/json"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

// The download list is saved (Config.Store) as a versioned JSON document.
// Everything read back is validated as if hostile: paths must be
// absolute and consistent with the recorded name, partial files must sit
// next to their target with the .crdownload suffix, sizes and strings
// are bounded. Downloads that were running when the browser stopped come
// back as interrupted (Retry resumes them).

const historyVersion = 1

type record struct {
	ID       int64     `json:"id"`
	URL      string    `json:"url"`
	Referrer string    `json:"referrer,omitempty"`
	MIME     string    `json:"mime,omitempty"`
	Name     string    `json:"name,omitempty"`
	Path     string    `json:"path,omitempty"`
	Tmp      string    `json:"tmp,omitempty"`
	Received int64     `json:"received"`
	Total    int64     `json:"total"`
	State    State     `json:"state"`
	Warning  Warning   `json:"warning,omitempty"`
	Kept     bool      `json:"kept,omitempty"`
	Err      string    `json:"err,omitempty"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end,omitempty"`
	// resumption (GET only)
	Req       string `json:"req,omitempty"` // original URL
	Initiator string `json:"initiator,omitempty"`
	TopLevel  string `json:"topLevel,omitempty"`
	Frame     bool   `json:"frame,omitempty"` // Request.Frame
	ETag      string `json:"etag,omitempty"`
	LastMod   string `json:"lastModified,omitempty"`
	Resumable bool   `json:"resumable,omitempty"`
	Retryable bool   `json:"retryable,omitempty"`
}

type historyDoc struct {
	Version int      `json:"version"`
	Items   []record `json:"items"`
}

func clip(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return s
}

// load reads the stored list.
func (m *Manager) load() {
	if m.cfg.Store == nil {
		return
	}
	data := m.cfg.Store.Load()
	if len(data) == 0 {
		return
	}
	var doc historyDoc
	if err := json.Unmarshal(data, &doc); err != nil || doc.Version != historyVersion {
		return
	}
	if len(doc.Items) > maxItems {
		doc.Items = doc.Items[len(doc.Items)-maxItems:]
	}
	for _, r := range doc.Items {
		j, ok := m.fromRecord(r)
		if !ok {
			continue
		}
		if _, dup := m.byID[j.it.ID]; dup {
			continue
		}
		m.jobs = append(m.jobs, j)
		m.byID[j.it.ID] = j
		if j.it.ID >= m.nextID {
			m.nextID = j.it.ID + 1
		}
		if j.tmp != "" {
			m.reserved[pathKey(j.tmp)] = true
			m.reserved[pathKey(j.it.Path)] = true
		}
	}
}

func (m *Manager) fromRecord(r record) (*job, bool) {
	if r.ID <= 0 || r.ID > 1<<50 || r.State < StateInProgress || r.State > StateBlocked ||
		r.Warning < WarnNone || r.Warning > WarnInsecure {
		return nil, false
	}
	j := &job{m: m}
	it := &j.it
	it.ID = r.ID
	it.URL = clip(r.URL, 2048)
	it.Referrer = clip(r.Referrer, 2048)
	it.MIME = clip(r.MIME, 128)
	it.Err = clip(r.Err, 200)
	it.Start, it.End = r.Start, r.End
	it.Received, it.Total = max(r.Received, 0), r.Total
	if it.Total < -1 {
		it.Total = -1
	}
	it.State, it.Warning = r.State, r.Warning
	j.kept = r.Kept
	if r.Path != "" {
		p := filepath.Clean(r.Path)
		name := filepath.Base(p)
		if !filepath.IsAbs(p) || p != r.Path || len(p) > 4096 || name != r.Name || SanitizeFilename(name) != name {
			return nil, false
		}
		it.Path, it.Name = p, name
		j.dir = filepath.Dir(p)
	}
	if r.Tmp != "" && it.Path != "" && r.Tmp == it.Path+partialExt && m.DirAllowed(j.dir) == nil {
		// (a record pointing into a protected directory never gets its
		// partial file resumed or finalized there)
		j.tmp = r.Tmp
	}
	if u, err := url.Parse(clip(r.Req, 8192)); err == nil && r.Req != "" && r.Retryable {
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "data", "file":
			j.req.URL = u
		}
	}
	if u, err := url.Parse(clip(r.Initiator, 8192)); err == nil && r.Initiator != "" {
		j.req.Initiator = u
	}
	if u, err := url.Parse(clip(r.TopLevel, 8192)); err == nil && r.TopLevel != "" {
		j.req.TopLevel = u
	}
	j.req.Frame = r.Frame
	if j.req.Frame && (j.req.TopLevel == nil || j.req.Initiator == nil) {
		j.req.URL = nil // the frame's cookie context is unknown: no retry
	}
	j.etag, j.lastMod = strongETag(r.ETag), clip(r.LastMod, 128)
	j.resumable = r.Resumable && j.req.URL != nil
	switch it.State {
	case StateInProgress, StatePaused:
		it.State, it.Err = StateFailed, "Interrupted"
	case StateWarning:
		if j.tmp == "" || it.Total < 0 || it.Received != it.Total {
			it.State, it.Err = StateFailed, "Interrupted"
		}
	}
	if it.State == StateFailed && j.tmp == "" {
		it.Received = 0
	}
	if it.State != StateFailed && it.State != StateWarning {
		j.tmp = ""
	}
	return j, true
}

func (j *job) record() record {
	it := j.it
	r := record{ID: it.ID, URL: it.URL, Referrer: it.Referrer, MIME: it.MIME, Name: it.Name, Path: it.Path, Tmp: j.tmp,
		Received: it.Received, Total: it.Total, State: it.State, Warning: it.Warning, Kept: j.kept, Err: it.Err,
		Start: it.Start, End: it.End, ETag: j.etag, LastMod: j.lastMod, Resumable: j.resumable, Retryable: j.retryable()}
	if r.Retryable && j.req.URL != nil && j.req.URL.Scheme != "blob" {
		r.Req = clip(j.req.URL.String(), 8192)
	} else {
		r.Retryable = false
	}
	if j.req.Initiator != nil {
		r.Initiator = clip(j.req.Initiator.String(), 8192)
	}
	if j.req.TopLevel != nil {
		r.TopLevel = clip(j.req.TopLevel.String(), 8192)
	}
	r.Frame = j.req.Frame
	if r.Name == "" { // not named yet: nothing to resume
		r.Tmp = ""
	}
	return r
}

// scheduleSave writes the list soon (debounced).
func (m *Manager) scheduleSave() {
	if m.cfg.Store == nil {
		return
	}
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	m.saveDirty = true
	if m.saveTimer == nil {
		m.saveTimer = time.AfterFunc(time.Second, m.saveNow)
	}
}

// saveNow writes the list if it changed.
func (m *Manager) saveNow() {
	if m.cfg.Store == nil {
		return
	}
	m.saveMu.Lock()
	defer m.saveMu.Unlock()
	if m.saveTimer != nil {
		m.saveTimer.Stop()
		m.saveTimer = nil
	}
	if !m.saveDirty {
		return
	}
	m.saveDirty = false
	m.mu.Lock()
	doc := historyDoc{Version: historyVersion, Items: make([]record, 0, len(m.jobs))}
	for _, j := range m.jobs {
		if j.it.State == StateBlocked {
			continue
		}
		doc.Items = append(doc.Items, j.record())
	}
	m.mu.Unlock()
	if data, err := json.Marshal(doc); err == nil {
		_ = m.cfg.Store.Save(data)
	}
}
