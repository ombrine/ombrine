package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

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
	artifactPrefix   = "browser-go://artifacts/"
)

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
	rest, ok := strings.CutPrefix(uri, artifactPrefix)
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
	c.srv.AddResource(mcp.Resource{
		URI: "browser-go://tabs", Name: "tabs", Title: "Open tabs", MimeType: "application/json",
		Description: "The tabs this session can use (id, title, URL), as JSON. Titles and URLs are page-controlled data.",
		Read: func(ctx context.Context, s *mcp.Session) ([]mcp.ResourceContents, error) {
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
				j := tabJSON{ID: tab.ID, Title: sanitizeText(tab.Title), URL: tab.URL, Current: tab.ID == cur}
				if c.blockedURL(tab.URL) != "" {
					j.Title, j.URL = "(internal page)", "(hidden)"
				}
				out = append(out, j)
			}
			b, _ := json.MarshalIndent(out, "", "  ")
			return []mcp.ResourceContents{{URI: "browser-go://tabs", MimeType: "application/json", Text: string(b)}}, nil
		},
	})
	c.srv.AddResource(mcp.Resource{
		URI: "browser-go://audit-log", Name: "audit-log", Title: "Agent audit log", MimeType: "text/plain",
		Description: "The browser's log of agent actions (the newest 200), as the user sees it.",
		Read: func(ctx context.Context, s *mcp.Session) ([]mcp.ResourceContents, error) {
			var b strings.Builder
			for _, e := range c.Audit(200) {
				b.WriteString(e.String() + "\n")
			}
			return []mcp.ResourceContents{{URI: "browser-go://audit-log", MimeType: "text/plain", Text: b.String()}}, nil
		},
	})
	c.srv.SetResourceReader(func(ctx context.Context, s *mcp.Session, uri string) ([]mcp.ResourceContents, error) {
		a, ok := c.artifacts.get(uri, s.ID)
		if !ok {
			return nil, mcp.ErrResourceNotFound
		}
		return []mcp.ResourceContents{{URI: uri, MimeType: a.mime, Blob: a.data}}, nil
	})
}
