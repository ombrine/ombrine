package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/internal/brand"
	"browser/mcp"
)

// artifactStore keeps generated files (PDFs, CPU profiles) for
// resources/read: at most 16 items and 64 MiB, oldest dropped.
type artifactStore struct {
	mu    sync.Mutex
	next  int
	items []artifact
	bytes int
}

type artifact struct {
	id         int
	session    string // only the session that made it may read it
	name, mime string
	data       []byte
	created    time.Time
}

const (
	maxArtifacts     = 16
	maxArtifactBytes = 64 << 20
	artifactPrefix   = resourceScheme + "artifacts/"
)

// Resource URIs. The scheme is the product's ID; URIs with the scheme of
// versions released before the rename (browser-go://) are accepted as
// aliases when reading.
const (
	resourceScheme       = brand.ID + "://"
	legacyResourceScheme = brand.LegacyName + "://"
	tabsURI              = resourceScheme + "tabs"
	auditURI             = resourceScheme + "audit-log"
)

// canonicalURI maps a browser-go:// resource URI to its current form.
func canonicalURI(uri string) string {
	if rest, ok := strings.CutPrefix(uri, legacyResourceScheme); ok {
		return resourceScheme + rest
	}
	return uri
}

func (s *artifactStore) put(session, name, mime string, data []byte) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	s.items = append(s.items, artifact{id: s.next, session: session, name: name, mime: mime, data: data, created: time.Now()})
	s.bytes += len(data)
	for len(s.items) > maxArtifacts || (s.bytes > maxArtifactBytes && len(s.items) > 1) {
		s.bytes -= len(s.items[0].data)
		s.items = s.items[1:]
	}
	return fmt.Sprintf("%s%d/%s", artifactPrefix, s.next, name)
}

func (s *artifactStore) get(uri, session string) (artifact, bool) {
	rest, ok := strings.CutPrefix(canonicalURI(uri), artifactPrefix)
	if !ok {
		return artifact{}, false
	}
	idStr, _, _ := strings.Cut(rest, "/")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		return artifact{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.items {
		if a.id == id && a.session == session {
			return a, true
		}
	}
	return artifact{}, false
}

func (c *Controller) registerResources() {
	readTabs := func(ctx context.Context, s *mcp.Session) ([]mcp.ResourceContents, error) {
		st, _ := s.Data.(*sessionState)
		if st == nil {
			return nil, fmt.Errorf("no session")
		}
		if !SessionScopes(s)[ScopeInspect] {
			return nil, fmt.Errorf("permission %q is not granted", ScopeInspect)
		}
		t := &call{c: c, s: s, st: st}
		type tabJSON struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			URL     string `json:"url"`
			Current bool   `json:"current"`
		}
		var out []tabJSON
		st.mu.Lock()
		cur := st.tab
		st.mu.Unlock()
		for _, tab := range c.visibleTabs(t) {
			j := tabJSON{ID: tab.ID, Title: showTitle(tab.Title), URL: showURL(tab.URL), Current: tab.ID == cur}
			if c.blockedURL(tab.URL) != "" {
				j.Title, j.URL = "(internal page)", "(hidden)"
			}
			out = append(out, j)
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		return []mcp.ResourceContents{{URI: tabsURI, MimeType: "application/json", Text: string(b)}}, nil
	}
	readAudit := func(ctx context.Context, s *mcp.Session) ([]mcp.ResourceContents, error) {
		if !SessionScopes(s)[ScopeInspect] {
			return nil, fmt.Errorf("permission %q is not granted", ScopeInspect)
		}
		// this session's entries only; targets and errors are page text
		id := shortID(s)
		var b strings.Builder
		for _, e := range c.Audit(maxAuditEntries) {
			if e.Session == id {
				b.WriteString(e.String() + "\n")
			}
		}
		lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
		if len(lines) > 200 {
			lines = lines[len(lines)-200:]
		}
		text := "This session's actions as the browser logged them (the newest 200; targets and errors come from pages):\n" +
			wrapUntrusted("", strings.Join(lines, "\n"))
		return []mcp.ResourceContents{{URI: auditURI, MimeType: "text/plain", Text: text}}, nil
	}
	// every read is audited like a tool call (resources/read)
	audited := func(fn func(context.Context, *mcp.Session, string) ([]mcp.ResourceContents, error)) func(context.Context, *mcp.Session, string) ([]mcp.ResourceContents, error) {
		return func(ctx context.Context, s *mcp.Session, uri string) (rc []mcp.ResourceContents, err error) {
			start := time.Now()
			defer func() {
				e := AuditEntry{Time: start, Session: shortID(s), Client: s.Label, Tool: "(read resource)", Args: oneLine(uri, 200), Outcome: "ok", Duration: time.Since(start)}
				if err != nil {
					e.Outcome = "error: " + oneLine(err.Error(), 100)
				}
				c.logAudit(e)
			}()
			return fn(ctx, s, uri)
		}
	}
	tabsRead := audited(func(ctx context.Context, s *mcp.Session, _ string) ([]mcp.ResourceContents, error) { return readTabs(ctx, s) })
	auditRead := audited(func(ctx context.Context, s *mcp.Session, _ string) ([]mcp.ResourceContents, error) { return readAudit(ctx, s) })
	c.srv.AddResource(mcp.Resource{
		URI: tabsURI, Name: "tabs", Title: "Open tabs", MimeType: "application/json",
		Description: "The tabs this session can use (id, title, URL), as JSON. Titles and URLs are page-controlled data.",
		Read:        func(ctx context.Context, s *mcp.Session) ([]mcp.ResourceContents, error) { return tabsRead(ctx, s, tabsURI) },
	})
	c.srv.AddResource(mcp.Resource{
		URI: auditURI, Name: "audit-log", Title: "Agent audit log", MimeType: "text/plain",
		Description: "The browser's log of this session's actions (the newest 200), as the user sees it.",
		Read:        func(ctx context.Context, s *mcp.Session) ([]mcp.ResourceContents, error) { return auditRead(ctx, s, auditURI) },
	})
	c.srv.SetResourceReader(audited(func(ctx context.Context, s *mcp.Session, uri string) ([]mcp.ResourceContents, error) {
		switch canonicalURI(uri) { // browser-go:// aliases
		case tabsURI:
			return readTabs(ctx, s)
		case auditURI:
			return readAudit(ctx, s)
		}
		a, ok := c.artifacts.get(uri, s.ID)
		if !ok {
			return nil, mcp.ErrResourceNotFound
		}
		return []mcp.ResourceContents{{URI: uri, MimeType: a.mime, Blob: a.data}}, nil
	}))
}
