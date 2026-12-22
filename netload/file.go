package netload

import (
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
)

var (
	ErrFileNotAllowed = errors.New("netload: file: access not allowed from this context")
	ErrNotRegularFile = errors.New("netload: not a regular file or directory")
)

var extTypes = map[string]string{
	".html": "text/html", ".htm": "text/html", ".xhtml": "application/xhtml+xml",
	".css": "text/css", ".js": "text/javascript", ".mjs": "text/javascript",
	".json": "application/json", ".svg": "image/svg+xml", ".png": "image/png",
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
	".bmp": "image/bmp", ".ico": "image/x-icon", ".txt": "text/plain", ".xml": "text/xml",
	".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf",
	".pdf": "application/pdf", ".wasm": "application/wasm", ".md": "text/plain",
}

// typeByExtension guesses a MIME type from a file name ("" if unknown).
func typeByExtension(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if t, ok := extTypes[ext]; ok {
		return t
	}
	if ext != "" {
		return mime.TypeByExtension(ext)
	}
	return ""
}

// filePath converts a file: URL to a local path of the running OS
// (Windows drive letters, UNC shares and device-name checks: fileurl.go).
func filePath(u *url.URL) (string, error) {
	return filePathFor(u, runtime.GOOS)
}

const maxDirEntries = 10000

func (l *Loader) fetchFile(req *Request, limit int64) (*Response, error) {
	p, err := filePath(req.URL)
	if err != nil {
		return nil, err
	}
	if !uncAllowed(p, req.Initiator, runtime.GOOS) {
		return nil, ErrFileNotAllowed
	}
	// Page-initiated loads never reach protected paths (filepolicy.go).
	guarded := req.Initiator != nil
	var real string
	if guarded {
		if real, err = l.checkProtectedPath(p, l.protectedRoots()); err != nil {
			return nil, err
		}
	}
	// O_NONBLOCK: opening a FIFO without a writer (or some devices) would
	// otherwise block forever; non-regular files are rejected below.
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("netload: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("netload: %w", err)
	}
	if guarded {
		if err := checkOpenedFile(st, real); err != nil {
			return nil, err
		}
	}
	resp := &Response{URL: StripFragment(req.URL), Status: 200, StatusText: "OK", Header: make(map[string][]string)}
	resp.URL.Fragment, resp.URL.RawFragment = req.URL.Fragment, req.URL.RawFragment
	switch {
	case st.IsDir():
		names, err := f.Readdirnames(maxDirEntries)
		if err != nil && err != io.EOF {
			return nil, fmt.Errorf("netload: %w", err)
		}
		sort.Strings(names)
		var b strings.Builder
		title := html.EscapeString(p)
		fmt.Fprintf(&b, "<!DOCTYPE html>\n<html><head><meta charset=\"utf-8\"><title>Index of %s</title></head><body><h1>Index of %s</h1><ul>\n", title, title)
		b.WriteString("<li><a href=\"../\">../</a></li>\n")
		for _, n := range names {
			suffix := ""
			if fi, err := os.Stat(filepath.Join(p, n)); err == nil && fi.IsDir() {
				suffix = "/"
			}
			href := (&url.URL{Path: n + suffix}).EscapedPath()
			if strings.Contains(n, ":") {
				href = "./" + href
			}
			fmt.Fprintf(&b, "<li><a href=\"%s\">%s%s</a></li>\n", html.EscapeString(href), html.EscapeString(n), suffix)
		}
		b.WriteString("</ul></body></html>\n")
		resp.Body = []byte(b.String())
		resp.Header.Set("Content-Type", "text/html; charset=utf-8")
	case st.Mode().IsRegular():
		if st.Size() > limit {
			return nil, ErrTooLarge
		}
		body, err := readLimited(f, limit, st.Size())
		if err != nil {
			return nil, err
		}
		resp.Body = body
		if t := typeByExtension(p); t != "" {
			resp.Header.Set("Content-Type", t)
		}
	default:
		// Devices, FIFOs, sockets: never read (could block or be infinite).
		return nil, ErrNotRegularFile
	}
	resp.finishType()
	return resp, nil
}
