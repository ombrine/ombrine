package agent

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"time"

	"browser/engine"
	"browser/mcp"
)

func (c *Controller) registerBrowserTools() {
	c.add(&toolDef{
		name: "browser_downloads", title: "Downloads", scope: ScopeBrowserData, readOnly: true,
		desc:   "List the browser's downloads (newest first): file name, state, size, source URL.",
		schema: `{"type": "object", "properties": {"max": {"type": "integer", "description": "Default 50, max 500"}}, "additionalProperties": false}`,
		handler: func(ctx context.Context, t *call) (string, []mcp.Content, error) {
			var a struct {
				Max int `json:"max"`
			}
			if err := t.parse(&a); err != nil {
				return "", nil, err
			}
			if a.Max <= 0 {
				a.Max = 50
			}
			a.Max = min(a.Max, 500)
			dm := c.cfg.Host.Downloads()
			if dm == nil {
				return "Downloads are not available in this browser.", nil, nil
			}
			items := dm.List()
			var lines []string
			for i := len(items) - 1; i >= 0 && len(lines) < a.Max; i-- {
				it := items[i]
				size := sizeStr(it.Received)
				if it.Total > 0 {
					size += "/" + sizeStr(it.Total)
				}
				lines = append(lines, fmt.Sprintf("#%d %s [%s] %s from %s", it.ID, oneLine(it.Name, 120), oneLine(engine.DownloadStatusEnglish(it), 60), size, oneLine(it.URL, 300)))
			}
			head := fmt.Sprintf("%d download(s)", len(items))
			if len(lines) == 0 {
				return head + ".", nil, nil
			}
			return head + ":\n" + wrapUntrusted("", strings.Join(lines, "\n")), nil, nil
		},
	})
	c.add(&toolDef{
		name: "browser_pdf", title: "Save the page as PDF", scope: ScopeInspect, page: true, readOnly: true,
		desc:    "Print the current page to PDF (vector output, as the print dialog does). Returns a resource link to the PDF (read it with resources/read) and, if the user configured an output folder, the saved file path.",
		schema:  schema(`"landscape": {"type": "boolean"}, "background": {"type": "boolean", "description": "Print background graphics"}, "page_ranges": {"type": "string", "description": "e.g. \"1-3, 5\""}, "paper": {"type": "string", "enum": ["letter", "a4", "legal"]}`),
		handler: c.pdfTool,
	})
	c.add(&toolDef{
		name: "browser_history_search", title: "Search browsing history", scope: ScopeBrowserData, readOnly: true,
		desc:   "Search the profile's browsing history by words in titles and URLs (empty query: most recent visits).",
		schema: `{"type": "object", "properties": {"query": {"type": "string"}, "max": {"type": "integer", "description": "Default 20, max 200"}}, "additionalProperties": false}`,
		handler: func(ctx context.Context, t *call) (string, []mcp.Content, error) {
			var a struct {
				Query string `json:"query"`
				Max   int    `json:"max"`
			}
			if err := t.parse(&a); err != nil {
				return "", nil, err
			}
			a.Max = clampInt(a.Max, 20, 200)
			prof := c.cfg.Host.Profile()
			if prof == nil || prof.History() == nil {
				return "No history in this profile.", nil, nil
			}
			visits := prof.History().Recent(a.Max)
			if strings.TrimSpace(a.Query) != "" {
				visits = prof.History().Search(a.Query, a.Max)
			}
			var lines []string
			for _, v := range visits {
				if c.blockedURL(v.URL) != "" {
					continue
				}
				lines = append(lines, fmt.Sprintf("%s  %s  %s", v.Time.Format("2006-01-02 15:04"), oneLine(v.Title, 120), oneLine(v.URL, 300)))
			}
			head := fmt.Sprintf("%d history entr(ies)", len(lines))
			if len(lines) == 0 {
				return head + ".", nil, nil
			}
			return head + ":\n" + wrapUntrusted("", strings.Join(lines, "\n")), nil, nil
		},
	})
	c.add(&toolDef{
		name: "browser_bookmarks_search", title: "Search bookmarks", scope: ScopeBrowserData, readOnly: true,
		desc:   "Search the profile's bookmarks by words in titles and URLs.",
		schema: `{"type": "object", "properties": {"query": {"type": "string"}, "max": {"type": "integer", "description": "Default 20, max 200"}}, "required": ["query"], "additionalProperties": false}`,
		handler: func(ctx context.Context, t *call) (string, []mcp.Content, error) {
			var a struct {
				Query string `json:"query"`
				Max   int    `json:"max"`
			}
			if err := t.parse(&a); err != nil {
				return "", nil, err
			}
			a.Max = clampInt(a.Max, 20, 200)
			prof := c.cfg.Host.Profile()
			if prof == nil || prof.Bookmarks() == nil {
				return "No bookmarks in this profile.", nil, nil
			}
			var lines []string
			for _, bm := range prof.Bookmarks().Search(a.Query, a.Max) {
				if bm.Folder || c.blockedURL(bm.URL) != "" {
					continue
				}
				lines = append(lines, fmt.Sprintf("%s  %s  (%s)", oneLine(bm.Title, 120), oneLine(bm.URL, 300), oneLine(prof.Bookmarks().Path(bm.Parent), 100)))
			}
			head := fmt.Sprintf("%d bookmark(s)", len(lines))
			if len(lines) == 0 {
				return head + ".", nil, nil
			}
			return head + ":\n" + wrapUntrusted("", strings.Join(lines, "\n")), nil, nil
		},
	})
}

func clampInt(v, def, max int) int {
	if v <= 0 {
		return def
	}
	return min(v, max)
}

func (c *Controller) pdfTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Landscape  bool   `json:"landscape"`
		Background bool   `json:"background"`
		PageRanges string `json:"page_ranges"`
		Paper      string `json:"paper"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	s := engine.PrintSettings{Landscape: a.Landscape, Background: a.Background, PageRanges: oneLine(a.PageRanges, 100)}
	switch a.Paper {
	case "a4":
		s.PaperWidth, s.PaperHeight = 793.7, 1122.5 // CSS px
	case "legal":
		s.PaperWidth, s.PaperHeight = 816, 1344
	}
	pctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	data, info, err := t.tab.Page.PrintToPDF(pctx, s)
	if err != nil {
		return "", nil, userErr("printing failed: %v", err)
	}
	if blocked := c.blockedURL(info.URL); blocked != "" {
		return "", nil, userErr("%s", blocked)
	}
	name := "page.pdf"
	if h := hostOf(info.URL); h != "" {
		name = safeFileName(h) + ".pdf"
	}
	uri := c.artifacts.put(t.s.ID, name, "application/pdf", data)
	msg := fmt.Sprintf("PDF of tab %s: %d page(s) printed of %d, %s.", t.tab.ID, len(info.Selected), info.Pages, sizeStr(int64(len(data))))
	if p := c.saveOutput(name, data); p != "" {
		msg += " Saved to " + p + "."
	}
	return msg, []mcp.Content{mcp.Link(uri, name, "application/pdf", "PDF of the page", int64(len(data)))}, nil
}

func hostOf(u string) string {
	o := originOf(u)
	if i := strings.Index(o, "://"); i >= 0 {
		return o[i+3:]
	}
	return ""
}

func safeFileName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
		if b.Len() >= 80 {
			break
		}
	}
	if b.Len() == 0 {
		return "file"
	}
	return b.String()
}

// saveOutput writes data into OutputDir (never overwriting), returning
// the path ("" if not configured or on error).
func (c *Controller) saveOutput(name string, data []byte) string {
	if c.cfg.OutputDir == "" {
		return ""
	}
	base := strings.TrimSuffix(name, filepath.Ext(name))
	ext := filepath.Ext(name)
	stamp := time.Now().Format("20060102-150405")
	for i := 0; i < 100; i++ {
		fn := fmt.Sprintf("%s-%s%s", base, stamp, ext)
		if i > 0 {
			fn = fmt.Sprintf("%s-%s-%d%s", base, stamp, i, ext)
		}
		p := filepath.Join(c.cfg.OutputDir, fn)
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return ""
		}
		_, werr := f.Write(data)
		if cerr := f.Close(); werr != nil || cerr != nil {
			return ""
		}
		return p
	}
	return ""
}

// cpuProfile profiles the process for d with runtime/pprof.
func (c *Controller) cpuProfile(ctx context.Context, t *call, d time.Duration) (string, []mcp.Content, error) {
	if !c.cpuBusy.CompareAndSwap(false, true) {
		return "", nil, userErr("a CPU profile is already running")
	}
	defer c.cpuBusy.Store(false)
	var buf bytes.Buffer
	if err := pprof.StartCPUProfile(&buf); err != nil {
		return "", nil, userErr("cannot start the CPU profiler: %v", err)
	}
	start := time.Now()
	tick := time.NewTicker(time.Second)
	timer := time.NewTimer(d)
	canceled := false
loop:
	for {
		select {
		case <-timer.C:
			break loop
		case <-ctx.Done():
			canceled = true
			break loop
		case <-tick.C:
			el := time.Since(start)
			t.mc.Progress(el.Seconds(), d.Seconds(), fmt.Sprintf("profiling %s/%s", el.Round(time.Second), d))
		}
	}
	tick.Stop()
	timer.Stop()
	pprof.StopCPUProfile()
	if canceled {
		return "", nil, ctx.Err()
	}
	data := buf.Bytes()
	summary, err := summarizeProfile(data, 25)
	if err != nil {
		summary = "(could not summarize the profile: " + err.Error() + ")"
	}
	name := "cpu.pprof"
	uri := c.artifacts.put(t.s.ID, name, "application/octet-stream", data)
	msg := fmt.Sprintf("CPU profile of the browser process over %s (all tabs and the engine; function names only, no page content).\n%s", time.Since(start).Round(time.Millisecond), summary)
	if p := c.saveOutput(name, data); p != "" {
		msg += "\nSaved to " + p + " (inspect with `go tool pprof`)."
	}
	return msg, []mcp.Content{mcp.Link(uri, name, "application/octet-stream", "pprof CPU profile (gzipped protobuf)", int64(len(data)))}, nil
}
