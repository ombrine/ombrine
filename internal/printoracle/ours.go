package printoracle

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"browser/engine"
	"browser/layout"
	"browser/netload"
)

// Server serves the case directory on a loopback-only HTTP server.
type Server struct {
	srv  *httptest.Server
	root string
}

// NewServer serves root (the cases directory) on 127.0.0.1.
func NewServer(root string) (*Server, error) {
	s := &Server{root: root}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ts.Listener.Close()
	ts.Listener = l
	ts.Start()
	s.srv = ts
	return s, nil
}

// Close stops the server.
func (s *Server) Close() { s.srv.Close() }

// URL returns the URL of a case.
func (s *Server) URL(c *Case) string { return s.srv.URL + "/" + c.Name + ".html" }

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	p := path.Clean(r.URL.Path)
	rel := strings.TrimPrefix(p, "/")
	if rel == "" || strings.Contains(rel, "..") || strings.HasPrefix(rel, "expect/") || strings.HasSuffix(rel, ".json") {
		http.NotFound(w, r)
		return
	}
	b, err := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(rel)))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	switch path.Ext(p) {
	case ".html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case ".png":
		w.Header().Set("Content-Type", "image/png")
	case ".svg":
		w.Header().Set("Content-Type", "image/svg+xml")
	case ".css":
		w.Header().Set("Content-Type", "text/css")
	}
	w.Write(b)
}

var scrollbarsOnce sync.Once

// RunOurs loads the case in our engine (headless) and prints it to PDF.
func RunOurs(ctx context.Context, srv *Server, c *Case) ([]byte, error) {
	set, err := c.Spec.EngineSettings()
	if err != nil {
		return nil, err
	}
	scrollbarsOnce.Do(func() {
		// as internal/oracle: no scrollbar gutters, like Chromium's
		// --hide-scrollbars (dev tool only)
		layout.ScrollbarSize = 0
		layout.ThinScrollbarSize = 0
	})
	p := engine.NewPage(engine.Config{
		Width: 800, Height: 800, DPR: 1,
		Loader:           netload.NewLoader(),
		ScriptingEnabled: true,
		ScriptTimeLimit:  5 * time.Second,
		OnDialog:         func(kind, msg, def string) (string, bool) { return def, true },
		OnOpenTab:        func(string) {},
	})
	defer p.Close()
	p.Navigate(srv.URL(c))
	ictx, cancel := context.WithTimeout(ctx, 15*time.Second)
	p.WaitIdle(ictx)
	cancel()
	pctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	pdf, _, err := p.PrintToPDF(pctx, set)
	return pdf, err
}
