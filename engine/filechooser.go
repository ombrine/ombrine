package engine

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"browser/dom"
	"browser/webapi"
)

// File selection for <input type=file>.
//
// Activating a mutable file input (a click, label activation, keyboard
// activation, or el.click() / el.showPicker() from script while the
// document has transient activation) asks the embedder to show a file
// chooser through Config.OnChooseFiles. One chooser is open per page at a
// time; requests while one is open, or without transient activation, are
// ignored (showPicker consumes the activation, as the HTML spec says). The
// embedder reads the chosen files (LoadChosenFiles) and completes the
// request with FileChooserRequest.Reply: the files become the input's
// selection with trusted input and change events, or, when the user
// cancelled, a cancel event fires and the selection is kept. The page
// never sees anything about the files before that.

// FileChooserRequest asks the embedder to let the user choose files for
// an <input type=file>.
type FileChooserRequest struct {
	Multiple  bool // the input has the multiple attribute
	Directory bool // webkitdirectory: choose a folder, upload its files
	// Accept are the input's accept tokens, lowercased and trimmed:
	// extensions (".pdf"), MIME types ("text/plain") and wildcards
	// ("image/*", "audio/*", "video/*"). Empty: any file.
	Accept []string
	// Origin is the requesting document's origin (for the dialog title).
	Origin string
	// Reply completes the request from any goroutine; only the first
	// call counts. No files means the user cancelled.
	Reply func(files []ChosenFile)
}

// ChosenFile is a file chosen by the user (LoadChosenFiles).
type ChosenFile struct {
	Name string // file name (no directory)
	Type string // MIME type guessed from the extension ("" if unknown)
	// RelativePath is the path below the chosen folder's parent
	// ("folder/sub/a.txt") for directory selections, else "".
	RelativePath string
	Data         []byte
	LastModified time.Time
}

// Limits of LoadChosenFiles.
const (
	chooserMaxDepth   = 32
	chooserMaxEntries = 100000 // directory entries looked at in total
)

// errChooserTooLarge is returned by LoadChosenFiles when the files exceed
// webapi.MaxBlobSize in total.
var errChooserTooLarge = errors.New("the selected files are too large")

// LoadChosenFiles reads the files the user chose in a file dialog (or
// dropped on a page): regular files are read whole; with directory,
// each path is a folder whose regular files are collected recursively
// (bounded depth and count, symbolic links skipped) with RelativePath
// set. Directories in a non-directory selection are skipped. At most
// webapi.MaxInputFiles files and webapi.MaxBlobSize bytes in total are
// read; more is an error. It does blocking I/O: call it off the UI and
// page goroutines.
func LoadChosenFiles(paths []string, directory bool) ([]ChosenFile, error) {
	type item struct{ path, rel string }
	var items []item
	entries := 0
	var walk func(dir, rel string, depth int) error
	walk = func(dir, rel string, depth int) error {
		if depth > chooserMaxDepth {
			return nil
		}
		f, err := os.Open(dir)
		if err != nil {
			return nil // unreadable folders are skipped
		}
		names, _ := f.Readdirnames(chooserMaxEntries - entries + 1)
		f.Close()
		sort.Strings(names)
		for _, name := range names {
			entries++
			if entries > chooserMaxEntries {
				return errors.New("the folder has too many files")
			}
			p := filepath.Join(dir, name)
			fi, err := os.Lstat(p)
			if err != nil {
				continue
			}
			switch {
			case fi.Mode().IsRegular():
				if len(items) >= webapi.MaxInputFiles {
					return fmt.Errorf("the folder has more than %d files", webapi.MaxInputFiles)
				}
				items = append(items, item{p, rel + "/" + name})
			case fi.IsDir():
				if err := walk(p, rel+"/"+name, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, p := range paths {
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		fi, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		switch {
		case directory && fi.IsDir():
			if err := walk(p, filepath.Base(p), 0); err != nil {
				return nil, err
			}
		case fi.Mode().IsRegular():
			if len(items) >= webapi.MaxInputFiles {
				return nil, fmt.Errorf("more than %d files", webapi.MaxInputFiles)
			}
			items = append(items, item{p, ""})
		}
	}
	out := make([]ChosenFile, 0, len(items))
	total := 0
	for _, it := range items {
		f, err := os.Open(it.path)
		if err != nil {
			if directory {
				continue
			}
			return nil, err
		}
		fi, err := f.Stat()
		if err != nil || !fi.Mode().IsRegular() {
			f.Close()
			continue
		}
		if fi.Size() > int64(webapi.MaxBlobSize-total) {
			f.Close()
			return nil, errChooserTooLarge
		}
		// the size may change while reading: bound the read itself
		data, err := io.ReadAll(io.LimitReader(f, int64(webapi.MaxBlobSize-total)+1))
		f.Close()
		if err != nil {
			return nil, err
		}
		if len(data) > webapi.MaxBlobSize-total {
			return nil, errChooserTooLarge
		}
		total += len(data)
		name := filepath.Base(it.path)
		out = append(out, ChosenFile{Name: name, Type: guessFileType(name), RelativePath: it.rel,
			Data: data, LastModified: fi.ModTime()})
	}
	return out, nil
}

// guessFileType returns the MIME type of a file name's extension.
func guessFileType(name string) string {
	ext := strings.ToLower(filepath.Ext(name))
	if ext == "" {
		return ""
	}
	t := mime.TypeByExtension(ext)
	if i := strings.IndexByte(t, ';'); i >= 0 {
		t = strings.TrimSpace(t[:i]) // "text/plain; charset=utf-8"
	}
	return t
}

// formFiles converts chosen files for webapi.SetInputFiles.
func formFiles(files []ChosenFile) []webapi.FormFile {
	out := make([]webapi.FormFile, 0, len(files))
	for _, f := range files {
		ff := webapi.FormFile{Name: f.Name, Type: f.Type, Data: f.Data, RelativePath: f.RelativePath}
		if !f.LastModified.IsZero() {
			ff.LastModified = float64(f.LastModified.UnixMilli())
		}
		out = append(out, ff)
	}
	return out
}

// parseAccept splits an accept attribute into its valid tokens.
func parseAccept(s string) []string {
	var out []string
	for _, tok := range strings.Split(s, ",") {
		tok = strings.ToLower(strings.TrimSpace(tok))
		switch {
		case len(tok) < 2 || len(tok) > 128:
		case tok[0] == '.':
			if !strings.ContainsAny(tok, "/\\*?") {
				out = append(out, tok)
			}
		case tok == "image/*" || tok == "audio/*" || tok == "video/*":
			out = append(out, tok)
		case strings.Count(tok, "/") == 1 && !strings.ContainsAny(tok, "*; \t"):
			out = append(out, tok)
		}
		if len(out) >= 64 {
			break
		}
	}
	return out
}

// fileChooser is a page's open file chooser.
type fileChooser struct {
	ds *docState
	n  *dom.Node
}

// fileInputMutable reports whether n is a file input whose selection the
// user may change.
func fileInputMutable(n *dom.Node) bool {
	return n != nil && n.IsHTMLElement("input") && n.InputType() == "file" && !n.IsDisabled()
}

// openFileChooser runs the activation behavior of file input n (with
// consume for showPicker). It reports whether a chooser was requested.
func (ds *docState) openFileChooser(n *dom.Node, consume bool) bool {
	p := ds.p
	if p.hidden || !fileInputMutable(n) || !n.IsConnected() || !ds.current() || p.cfg.OnChooseFiles == nil {
		return false
	}
	if fc := p.fc; fc != nil && fc.ds.current() && fc.n.IsConnected() {
		return false // one chooser at a time
	}
	if consume {
		if !ds.consumeActivation() {
			return false
		}
	} else if !ds.hasTransientActivation() {
		return false
	}
	fc := &fileChooser{ds: ds, n: n}
	p.fc = fc
	var once sync.Once
	req := FileChooserRequest{
		Multiple:  n.HasAttribute("multiple"),
		Directory: n.HasAttribute("webkitdirectory"),
		Accept:    parseAccept(n.GetAttr("accept")),
		Origin:    ds.org.Serialize(),
	}
	req.Reply = func(files []ChosenFile) {
		once.Do(func() {
			if !ds.post("user-interaction", func() { ds.fileChooserDone(fc, files) }) {
				p.post("user-interaction", func() {
					if p.fc == fc {
						p.fc = nil
					}
				})
			}
		})
	}
	cb := p.cfg.OnChooseFiles
	p.safely("OnChooseFiles", func() { cb(req) })
	return true
}

// fileChooserDone applies the result of chooser fc.
func (ds *docState) fileChooserDone(fc *fileChooser, files []ChosenFile) {
	p := ds.p
	if p.fc == fc {
		p.fc = nil
	}
	n := fc.n
	if !n.IsConnected() || !fileInputMutable(n) || n.OwnerDocument != ds.doc {
		return
	}
	if len(files) == 0 {
		ds.dispatch(n, dom.NewEvent("cancel", true, false))
		return
	}
	if len(files) > 1 && !n.HasAttribute("multiple") {
		files = files[:1]
	}
	_ = ds.setFiles(n, formFiles(files))
}

// setFiles makes files the selection of file input n and fires the
// trusted input and change events (the user choosing files, AgentSetFiles,
// a drop on the input).
func (ds *docState) setFiles(n *dom.Node, files []webapi.FormFile) error {
	if err := webapi.SetInputFiles(n, files); err != nil {
		return err
	}
	in := dom.NewEvent("input", true, false)
	in.Composed = true
	ds.dispatch(n, in)
	ds.dispatch(n, dom.NewEvent("change", true, false))
	ds.p.dirty = true
	return nil
}

// ShowFileChooser implements webapi.FileChooserHost (input.showPicker()
// on a file input): it needs and consumes transient activation.
func (h webHost) ShowFileChooser(n *dom.Node) bool {
	return h.ds.openFileChooser(n, true)
}

var _ webapi.FileChooserHost = webHost{}
