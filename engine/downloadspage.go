package engine

import (
	"bytes"
	"errors"
	"fmt"
	htmltemplate "html/template"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/download"
	"browser/netload"
	"browser/profile"
)

// about:downloads: the download list (Config.Downloads), like Chromium's
// chrome://downloads. Like the other internal pages it is built from a
// fixed html/template (every value escaped), runs without scripts in an
// opaque origin and can only be opened from the address bar (Ctrl+J) or
// another internal page. Its actions (pause, resume, cancel, retry,
// keep, discard, remove, open, show in folder, clear) are buttons of the
// page's own forms, handled in the document by the internal page channel
// (internalchannel.go): no navigation, no token, and web content can
// never drive them. While downloads are in progress the channel updates
// the page in place every second (no reload: scroll position and focus
// stay).

const maxDownloadRows = 500

var downloadsTemplate = htmltemplate.Must(htmltemplate.New("downloads").Parse(`<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>Downloads</title><style>` + internalCSS + `
.dl{display:flex;gap:14px;align-items:flex-start;padding:12px 0;border-bottom:1px solid #eee}
.dl .ic{flex:none;width:36px;height:44px;border:1px solid #bbb;border-radius:3px;background:#f4f6f8;font-size:10px;color:#555;text-align:center;line-height:44px;overflow:hidden}
.dl .bd{flex:1;min-width:0}
.dl .nm{font-size:15px;color:#1a0dab;text-decoration:none;word-break:break-all}
.dl .nm.off{color:#777;text-decoration:line-through}
.dl .src{color:#006621;font-size:12px;word-break:break-all;margin-top:2px}
.dl .st{color:#555;font-size:13px;margin-top:4px}
.dl .st.err{color:#b00}
.dl .wn{background:#fff4e5;border:1px solid #e0b060;padding:6px 10px;margin-top:6px;font-size:13px}
.dl .acts{margin-top:6px;font-size:13px}
.dl .acts a{margin-right:14px;color:#1a73e8;text-decoration:none}
.dl .acts a.danger{color:#b00}
.dl .acts button.link{margin-right:14px}
.dl form.bd{margin:0}
.dl button.nm{font-size:15px;word-break:break-all}
.bar{height:4px;background:#e3e6ea;border-radius:2px;margin-top:6px;overflow:hidden;max-width:420px}
.bar div{height:4px;background:#1a73e8}
.tools{display:flex;gap:16px;align-items:center;margin:10px 0;color:#555;font-size:13px}
</style></head><body>
<header><h1>Downloads</h1><nav><a href="about:history">History</a><a href="about:bookmarks">Bookmarks</a><a href="about:downloads">Downloads</a><a href="about:settings">Settings</a></nav>
<form action="about:downloads" method="get"><input type="text" name="q" value="{{.Q}}" placeholder="Search downloads"><input type="submit" value="Search"></form></header>
<main>
{{if .NoManager}}<p class="note">Downloads are not available in this window.</p>{{else}}
<div class="tools"><span>Saving to <b>{{.Dir}}</b>{{if .Ask}} (asking where to save each file){{end}} · <a href="about:settings#downloads">Change</a></span>{{if .Clear}}<form class="inl" action="about:downloads" method="post"><button type="submit" class="link" name="do" value="clear">Clear all</button></form>{{end}}</div>
{{if .Private}}<p class="note">Downloads of this private window are not kept in the download history.</p>{{end}}
{{if not .Rows}}<p class="note">{{if .Q}}No downloads match <b>{{.Q}}</b>.{{else}}Files you download appear here.{{end}}</p>{{end}}
{{range .Rows}}{{if .Day}}<div class="day" id="day-{{.DayKey}}">{{.Day}}</div>{{end}}<div class="dl" id="dl{{.ID}}"><div class="ic">{{.Ext}}</div><form class="bd" action="about:downloads" method="post"><input type="hidden" name="id" value="{{.ID}}">
{{if .Open}}<button type="submit" class="link nm" name="do" value="open">{{.Name}}</button>{{else}}<span class="nm{{if .Off}} off{{end}}">{{.Name}}</span>{{end}}
<div class="src">{{.Source}}</div>
<div class="st{{if .Error}} err{{end}}">{{.Status}}</div>
{{if .Progress}}<div class="bar"><div style="width:{{.Progress}}%"></div></div>{{end}}
{{if .Warning}}<div class="wn">{{.Warning}}</div>{{end}}
<div class="acts">{{range .Acts}}<button type="submit" class="link{{if .Danger}} danger{{end}}" name="do" value="{{.Do}}">{{.Label}}</button>{{end}}</div>
</form></div>
{{end}}
{{if .Truncated}}<p class="note">Showing the {{.Shown}} most recent downloads.</p>{{end}}
{{end}}
</main>
{{if .ConfirmID}}<div class="modal"><div class="dlg" role="dialog" aria-modal="true" aria-labelledby="dlgt"><h2 id="dlgt">Open this file?</h2><p>{{.Warn}}</p>
<form action="about:downloads" method="post"><input type="hidden" name="id" value="{{.ConfirmID}}"><div class="acts2"><button type="submit" name="do" value="dismiss" data-cancel autofocus>Cancel</button><button type="submit" class="primary" name="do" value="openconfirmed" data-guard>Open anyway</button></div></form></div></div>{{end}}
{{if .Msg}}<div id="toast" class="toast" role="status">{{.Msg}}</div>{{end}}
</body></html>`))

type dlAct struct {
	Label, Do string
	Danger    bool
}

type dlRow struct {
	ID                                              int64
	Day, DayKey, Ext, Name, Source, Status, Warning string
	Open, Off, Error                                bool
	Progress                                        int // percent (0: no bar)
	Acts                                            []dlAct
}

type dlPage struct {
	Q, Msg, Warn, Dir string
	ConfirmID         int64 // the dangerous file whose opening needs confirming
	Clear             bool
	NoManager         bool
	Private, Ask      bool
	Rows              []dlRow
	Truncated         bool
	Shown             int
}

// FormatBytes formats a size like Chromium's download UI ("1.5 MB").
func FormatBytes(n int64) string {
	switch {
	case n < 0:
		return "?"
	case n < 1000:
		return strconv.FormatInt(n, 10) + " B"
	case n < 1000*1000:
		return fmt.Sprintf("%.0f kB", float64(n)/1000)
	case n < 1000*1000*1000:
		return fmt.Sprintf("%.1f MB", float64(n)/1e6)
	}
	return fmt.Sprintf("%.2f GB", float64(n)/1e9)
}

// DownloadStatus is the status line of a download (shared with the UI
// bubble).
func DownloadStatus(it download.Item) string {
	switch it.State {
	case download.StateInProgress, download.StatePaused:
		if it.Waiting != "" {
			return it.Waiting
		}
		s := FormatBytes(it.Received)
		if it.Total >= 0 {
			s += " of " + FormatBytes(it.Total)
		}
		if it.State == download.StatePaused {
			return s + ", paused"
		}
		if it.Speed > 0 {
			s += ", " + FormatBytes(int64(it.Speed)) + "/s"
			if it.Total > it.Received {
				s += ", " + remaining(time.Duration(float64(it.Total-it.Received)/it.Speed*float64(time.Second))) + " left"
			}
		}
		return s
	case download.StateWarning:
		return FormatBytes(it.Received) + " — waiting for your decision"
	case download.StateComplete:
		if it.Missing {
			return "Deleted"
		}
		return FormatBytes(it.Total) + " — Done"
	case download.StateCancelled:
		return "Cancelled"
	case download.StateFailed:
		return "Failed — " + it.Err
	case download.StateBlocked:
		return "Blocked — " + it.Err
	}
	return ""
}

func remaining(d time.Duration) string {
	switch {
	case d < time.Minute:
		return strconv.Itoa(int(d.Seconds())+1) + " s"
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())+1) + " min"
	case d < 1000*time.Hour:
		return strconv.Itoa(int(d.Hours())) + " h"
	}
	return "a long time"
}

// DownloadWarning is the warning text of a download that needs a
// decision.
func DownloadWarning(it download.Item) string {
	if it.State != download.StateWarning && it.State != download.StateInProgress {
		return "" // decided (kept or discarded) or ended
	}
	switch it.Warning {
	case download.WarnDangerous:
		return "This type of file can harm your computer. Keep it only if you trust " + hostOf(it.URL) + "."
	case download.WarnInsecure:
		return "Insecure download: this file was sent over an unencrypted connection from a secure page and could have been tampered with."
	}
	return ""
}

func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	if strings.HasPrefix(raw, "data:") {
		return "this page"
	}
	return "its source"
}

func extLabel(name string) string {
	e := strings.TrimPrefix(filepath.Ext(name), ".")
	if e == "" || len(e) > 5 {
		return "FILE"
	}
	return strings.ToUpper(e)
}

// shellMu serializes the OS file-manager calls started from the page.
var shellMu sync.Mutex

// showFolderWait is how long "Show in folder" waits for the OS before the
// page is rendered (a later failure still opens the folder in a tab).
const showFolderWait = 700 * time.Millisecond

// showFolderFallback handles a failed "Show in folder": no file manager
// could be reached, so the folder's file: listing opens in a new tab (as a
// navigation from this internal page, policy.go), and the message for the
// page says so.
func (p *Page) showFolderFallback(dm *download.Manager, id int64, err error) string {
	p.console("warn", "Show in folder: "+err.Error())
	it, ok := dm.Get(id)
	if !ok || it.Path == "" || errors.Is(err, download.ErrMissing) {
		return "Could not show the file: " + strings.TrimPrefix(err.Error(), "download: ")
	}
	dir := filepath.Dir(it.Path)
	if p.cfg.OnNewTab == nil {
		return "No file manager could be opened. The file is in " + dir + "."
	}
	p.cfg.OnNewTab(NewTabRequest{URL: netload.FilePathToURL(dir), Initiator: "about:downloads"})
	return "No file manager could be opened, so the folder " + dir + " is shown in a new tab."
}

// downloadsPage builds about:downloads. View parameter: q (search).
// Actions (ic.Action, through the channel): do=pause|resume|retry|cancel|
// keep|discard|remove|show|open|openconfirmed|dismiss&id=, do=clear.
func (p *Page) downloadsPage(q url.Values, ic *ipCtx) string {
	d := dlPage{Q: strings.TrimSpace(q.Get("q"))}
	if len(d.Q) > 512 {
		d.Q = clipUTF8(d.Q, 512)
	}
	dm := p.cfg.Downloads
	if dm == nil {
		d.NoManager = true
		return renderDownloads(d)
	}
	if do := q.Get("do"); do != "" && ic.Action {
		var confirm bool
		d.Msg, d.Warn, confirm = p.downloadAction(dm, do, q)
		if confirm {
			d.ConfirmID, _ = strconv.ParseInt(q.Get("id"), 10, 64)
		} else if d.Warn != "" {
			d.Msg, d.Warn = d.Warn, ""
		}
	}
	if !ic.Tick {
		dm.Refresh() // files deleted meanwhile (stat calls: not on every live refresh)
	}
	d.Dir = dm.DownloadDir()
	if d.Dir == "" {
		d.Dir = "(no Downloads folder)"
	}
	if prof := p.cfg.Profile; prof != nil {
		d.Private = prof.InMemory()
		d.Ask = prof.Prefs().Get().AskWhereToSave
	}
	items := dm.List()
	q0 := strings.ToLower(d.Q)
	lastDay := ""
	for _, it := range items {
		if q0 != "" && !strings.Contains(strings.ToLower(it.Name+" "+it.URL), q0) {
			continue
		}
		if len(d.Rows) >= maxDownloadRows {
			d.Truncated = true
			continue
		}
		name := it.Name
		if name == "" {
			name = displayTitle("", it.URL)
		}
		r := dlRow{ID: it.ID, Ext: extLabel(name), Name: name, Source: it.URL, Status: DownloadStatus(it), Warning: DownloadWarning(it)}
		if t := it.Start.Local(); !it.Start.IsZero() {
			if day := t.Format("Monday, 2 January 2006"); day != lastDay {
				r.Day, r.DayKey, lastDay = day, t.Format("2006-01-02"), day
			}
		}
		r.Error = it.State == download.StateFailed || it.State == download.StateBlocked
		r.Off = it.State == download.StateCancelled || it.Missing || r.Error
		if it.Total > 0 && (it.State == download.StateInProgress || it.State == download.StatePaused) && it.Waiting == "" {
			r.Progress = int(min(100, max(1, it.Received*100/it.Total)))
		}
		add := func(label, do string, danger bool) {
			r.Acts = append(r.Acts, dlAct{Label: label, Do: do, Danger: danger})
		}
		switch it.State {
		case download.StateInProgress:
			if it.Warning != download.WarnNone {
				add("Keep", "keep", false)
				add("Discard", "discard", true)
			} else {
				if it.CanPause {
					add("Pause", "pause", false)
				}
				add("Cancel", "cancel", true)
			}
		case download.StatePaused:
			add("Resume", "resume", false)
			add("Cancel", "cancel", true)
		case download.StateWarning:
			add("Keep", "keep", false)
			add("Discard", "discard", true)
		case download.StateComplete:
			if !it.Missing {
				r.Open = !it.Executable
				add("Show in folder", "show", false)
			}
			add("Remove from list", "remove", false)
		case download.StateFailed, download.StateCancelled:
			if it.CanResume && it.State == download.StateFailed {
				add("Resume", "retry", false)
			} else if it.CanRetry {
				add("Retry", "retry", false)
			}
			add("Remove from list", "remove", false)
		default:
			add("Remove from list", "remove", false)
		}
		d.Rows = append(d.Rows, r)
	}
	d.Shown = len(d.Rows)
	d.Clear = len(items) > 0
	return renderDownloads(d)
}

// downloadAction runs one verified action. confirm is set when opening
// needs the user's confirmation (warn holds the question).
func (p *Page) downloadAction(dm *download.Manager, do string, q url.Values) (msg, warn string, confirm bool) {
	id, _ := strconv.ParseInt(q.Get("id"), 10, 64)
	var err error
	switch do {
	case "pause":
		err = dm.Pause(id)
	case "resume":
		err = dm.Resume(id)
	case "retry":
		err = dm.Retry(id)
	case "cancel":
		err = dm.Cancel(id)
	case "keep":
		err = dm.Keep(id)
	case "discard":
		err = dm.Discard(id)
	case "remove":
		err = dm.Remove(id)
	case "dismiss":
	case "clear":
		dm.ClearHistory()
		return "Cleared the download list (the files were kept).", "", false
	case "show":
		res := make(chan error, 1)
		go func() {
			shellMu.Lock()
			defer shellMu.Unlock()
			res <- dm.ShowInFolder(id)
		}()
		select {
		case err := <-res:
			if err != nil {
				return p.showFolderFallback(dm, id, err), "", false
			}
		case <-time.After(showFolderWait):
			go func() {
				if err := <-res; err != nil {
					p.post("downloads", func() { p.showFolderFallback(dm, id, err) })
				}
			}()
		}
		return "", "", false
	case "open", "openconfirmed":
		it, ok := dm.Get(id)
		if !ok {
			return "", "", false
		}
		switch err := dm.Open(id, false); {
		case errors.Is(err, download.ErrNeedsConfirm) && do == "open":
			return "", it.Name + ": this type of file can harm your computer. Open it with its default application?", true
		case errors.Is(err, download.ErrExecutable):
			return "", it.Name + ": " + err.Error() + ".", false
		case errors.Is(err, download.ErrNeedsConfirm):
			go func() {
				shellMu.Lock()
				defer shellMu.Unlock()
				if err := dm.Open(id, true); err != nil {
					p.console("warn", "Open download: "+err.Error())
				}
			}()
			return "", "", false
		case err != nil:
			return "", it.Name + ": " + err.Error(), false
		}
		return "", "", false
	default:
		return "Unknown action.", "", false
	}
	if err != nil && !errors.Is(err, download.ErrBusy) {
		return err.Error(), "", false
	}
	return "", "", false
}

func renderDownloads(d dlPage) string {
	var buf bytes.Buffer
	if err := downloadsTemplate.Execute(&buf, d); err != nil {
		return errorPageHTML("about:downloads", err)
	}
	return buf.String()
}

// Downloads section of about:settings (registered once a page with a
// download manager exists, replacing the placeholder).
var registerDownloadSettings sync.Once

var downloadSettingsTemplate = htmltemplate.Must(htmltemplate.New("s-downloads").Parse(`<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<div class="opt"><span class="lab">Location<div class="desc">Folder for downloaded files. Empty: your Downloads folder ({{.Default}}).</div><input type="text" class="wide" name="dir" value="{{.Dir}}" placeholder="{{.Default}}"></span></div>
<div class="opt"><span class="lab">Ask where to save each file before downloading</span><input type="checkbox" name="ask"{{if .Ask}} checked{{end}}></div>
</form>
<p class="note"><a href="about:downloads">Show downloads</a> (Ctrl+J)</p>`))

func downloadSettingsSection() SettingsSection {
	return SettingsSection{ID: "downloads", Title: "Downloads", Order: 500,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			p := c.Prefs.Get()
			var buf bytes.Buffer
			if err := downloadSettingsTemplate.Execute(&buf, map[string]any{"C": c, "Dir": p.DownloadDir, "Ask": p.AskWhereToSave,
				"Default": download.DefaultDir()}); err != nil {
				return ""
			}
			return htmltemplate.HTML(buf.String())
		},
		Action: func(c *SettingsContext, f url.Values) string {
			dir := strings.TrimSpace(f.Get("dir"))
			if dir != "" {
				if strings.HasPrefix(dir, "~"+string(filepath.Separator)) || dir == "~" {
					if home, err := os.UserHomeDir(); err == nil {
						dir = filepath.Join(home, dir[1:])
					}
				}
				var protected []string
				if c.Profile != nil && c.Profile.Dir() != "" {
					protected = append(protected, c.Profile.Dir())
				}
				if pd, err := profile.DefaultDir(); err == nil {
					protected = append(protected, pd)
				}
				if cd, err := profile.DefaultCacheDir(); err == nil {
					protected = append(protected, cd)
				}
				if err := download.CheckDir(dir, protected...); err != nil {
					return "Download location not changed: " + err.Error() + "."
				}
				dir = filepath.Clean(dir)
			}
			err := c.Prefs.Update(func(p *profile.Prefs) {
				p.DownloadDir = dir
				p.AskWhereToSave = f.Get("ask") == "on"
			})
			if err != nil {
				return "Could not save the settings: " + err.Error()
			}
			return "Saved."
		}}
}
