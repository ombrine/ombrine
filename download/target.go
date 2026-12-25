package download

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"browser/netload"
)

// Where downloads are written.
//
// The file name comes from the response (SuggestFilename: sanitized, at
// most MaxNameBytes, no path separators) and is made unique in the
// target directory. The directory is resolved to its canonical path
// (symlinks followed once, when the download starts) and must not be, or
// be inside, a protected directory (the browser profile). The partial
// file "<name>.crdownload" is created with O_EXCL (and O_NOFOLLOW where
// available), so neither an existing file nor a symlink planted at that
// name is ever opened; the finished file is linked to its final name
// (link fails if the name exists, so nothing is overwritten) and the
// partial name removed, with a rename fallback on file systems without
// hard links. Only a file the user explicitly chose in the save dialog
// may be replaced.

const partialExt = ".crdownload"

// pathKey identifies a path for reservations (case-insensitive file
// systems on Windows and macOS).
func pathKey(p string) string {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(p)
	}
	return p
}

// within reports whether p is root or below it (both canonical).
func within(p, root string) bool {
	p, root = pathKey(filepath.Clean(p)), pathKey(filepath.Clean(root))
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// canonical resolves symlinks in an existing path (the path itself if it
// cannot be resolved).
func canonical(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		if a, err := filepath.Abs(r); err == nil {
			return a
		}
		return r
	}
	return filepath.Clean(p)
}

// canonicalDeep is canonical for a path that may not exist yet: the
// deepest existing ancestor has its symlinks resolved and the missing
// components are appended (so a new folder below a symlink to a
// protected directory is recognised as inside it).
func canonicalDeep(p string) string {
	p = filepath.Clean(p)
	rest := ""
	for i := 0; i < 256; i++ {
		if _, err := os.Lstat(p); err == nil {
			return filepath.Join(canonical(p), rest)
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
	return filepath.Join(p, rest)
}

// protectedPath reports whether dir is (inside) one of the protected
// directories, lexically or after resolving symlinks.
func protectedPath(dir string, protected []string) bool {
	dir = filepath.Clean(dir)
	c := canonicalDeep(dir)
	for _, p := range protected {
		if p != "" && (within(c, canonicalDeep(p)) || within(dir, filepath.Clean(p))) {
			return true
		}
	}
	return false
}

// unsafeDirPrefix reports Windows extended-length, device or UNC path
// prefixes (\\?\, \\.\, \??\, \\, //, and mixed-slash variants such as
// \/ and /\) that can bypass filepath.Rel protected-directory checks or
// trigger remote SMB traffic.
func unsafeDirPrefix(dir string) bool {
	norm := strings.ReplaceAll(dir, `\`, "/")
	return strings.HasPrefix(norm, "//") || strings.HasPrefix(norm, "/??/") || norm == "/??"
}

// prepareDir validates (and creates) a download directory and returns
// its canonical path.
func (m *Manager) prepareDir(dir string) (string, error) {
	if dir == "" || unsafeDirPrefix(dir) || !filepath.IsAbs(dir) || len(dir) > 4096 || strings.ContainsRune(dir, 0) {
		return "", errNoFolder
	}
	dir = filepath.Clean(dir)
	if protectedPath(dir, m.cfg.ProtectedDirs) {
		return "", errProtected // before creating anything there
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fileErr(err)
	}
	c := canonical(dir)
	fi, err := os.Stat(c)
	if err != nil {
		return "", fileErr(err)
	}
	if !fi.IsDir() {
		return "", errNoFolder
	}
	for _, p := range m.cfg.ProtectedDirs {
		if p == "" {
			continue
		}
		if within(c, canonical(p)) || within(dir, filepath.Clean(p)) {
			return "", errProtected
		}
	}
	return c, nil
}

// DirAllowed reports whether dir may be used as the download directory
// (CheckDir with the manager's protected directories).
func (m *Manager) DirAllowed(dir string) error { return CheckDir(dir, m.cfg.ProtectedDirs...) }

// CheckDir reports whether dir may be configured as the download
// directory: an absolute path that is not (inside) one of the protected
// directories and, if it exists, a directory.
func CheckDir(dir string, protected ...string) error {
	if dir == "" || unsafeDirPrefix(dir) || !filepath.IsAbs(dir) || strings.ContainsRune(dir, 0) || len(dir) > 4096 {
		return errors.New("not an absolute path")
	}
	c := canonical(filepath.Clean(dir))
	if protectedPath(dir, protected) {
		return errors.New("the browser profile folder cannot hold downloads")
	}
	if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
		return errors.New("not a folder")
	}
	return nil
}

// downloadDir is the configured directory or the OS Downloads folder.
func (m *Manager) downloadDir() string {
	if m.cfg.Dir != nil {
		if d := m.cfg.Dir(); d != "" {
			return d
		}
	}
	return DefaultDir()
}

// DownloadDir reports the directory downloads go to.
func (m *Manager) DownloadDir() string { return m.downloadDir() }

func lexists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil || !errors.Is(err, os.ErrNotExist)
}

// prepareTarget names the download and creates its partial file (first
// attempt only): the name from the response, warnings, the directory
// (asking the user when configured to) and a unique name in it.
func (j *job) prepareTarget(ctx context.Context, gen int, resp *netload.Response) error {
	m := j.m
	m.mu.Lock()
	ready := j.tmp != ""
	m.mu.Unlock()
	if ready {
		return nil
	}
	suggested := ""
	if suggestedNameAllowed(&j.req, resp) {
		suggested = j.req.Suggested
	}
	name := SuggestFilename(NameInput{Disposition: resp.Header.Get("Content-Disposition"), URL: resp.URL,
		Suggested: suggested, MIME: nameMIME(resp.ContentType, resp.Body)})
	m.mu.Lock()
	keepName := j.it.Name != "" // a retried download keeps its name
	if keepName {
		name = j.it.Name
	}
	m.mu.Unlock()
	warn := WarnNone
	head := resp.Body
	if len(head) > sniffLen {
		head = head[:sniffLen]
	}
	execContent := false
	if DangerOf(name) != DangerNone {
		warn = WarnDangerous
	} else if DangerOfContent(name, resp.ContentType, head) != DangerNone ||
		DangerOfContent(name, resp.Header.Get("Content-Type"), nil) != DangerNone {
		warn, execContent = WarnDangerous, true
	}
	if warn == WarnNone && insecureDownload(j.req.Initiator, resp) {
		warn = WarnInsecure
	}
	dir := m.downloadDir()
	overwrite := false
	if !keepName && m.cfg.AskSave != nil && (j.req.SaveAs || m.cfg.AskWhereToSave != nil && m.cfg.AskWhereToSave()) {
		// the dialog opens in the downloads folder: create it on demand
		// first, as Chromium does (a missing ~/Downloads)
		_, _ = m.prepareDir(dir)
		path, ok, err := j.askSave(ctx, gen, dir, name)
		if err != nil {
			return err
		}
		if !ok {
			m.mu.Lock()
			j.stop = stopCancel
			m.mu.Unlock()
			return context.Canceled
		}
		d, base := filepath.Split(path)
		if s := SanitizeFilename(base); s != "" {
			overwrite = s == base && lexists(path)
			base = s
		} else {
			base = name
		}
		dir, name = filepath.Clean(d), base
	}
	cdir, err := m.prepareDir(dir)
	if err != nil {
		return err
	}
	for try := 0; try < 8; try++ {
		final := name
		if !overwrite {
			m.mu.Lock()
			res := make(map[string]bool, len(m.reserved))
			for k := range m.reserved {
				res[k] = true
			}
			m.mu.Unlock()
			final = UniqueName(name, func(n string) bool {
				p := filepath.Join(cdir, n)
				return res[pathKey(p)] || res[pathKey(p+partialExt)] || lexists(p) || lexists(p+partialExt)
			})
		}
		target := filepath.Join(cdir, final)
		if filepath.Dir(target) != cdir || filepath.Base(target) != final {
			return errors.New("Invalid file name")
		}
		tmp := target + partialExt
		m.mu.Lock()
		if m.reserved[pathKey(tmp)] || !overwrite && m.reserved[pathKey(target)] {
			m.mu.Unlock()
			continue
		}
		m.reserved[pathKey(tmp)] = true
		m.reserved[pathKey(target)] = true
		m.mu.Unlock()
		f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, 0o644)
		if err != nil {
			m.mu.Lock()
			delete(m.reserved, pathKey(tmp))
			delete(m.reserved, pathKey(target))
			m.mu.Unlock()
			if errors.Is(err, os.ErrExist) && try < 7 {
				continue
			}
			return fileErr(err)
		}
		f.Close()
		m.mu.Lock()
		if j.gen != gen {
			m.mu.Unlock()
			os.Remove(tmp)
			return context.Canceled
		}
		j.dir, j.tmp, j.overwrite = cdir, tmp, overwrite
		j.it.Name, j.it.Path = final, target
		j.it.Warning = warn
		j.execContent = execContent
		m.mu.Unlock()
		m.notify()
		return nil
	}
	return errors.New("Could not create the file")
}

// askSave asks the user for a path; ok=false: cancelled.
func (j *job) askSave(ctx context.Context, gen int, dir, name string) (string, bool, error) {
	m := j.m
	type answer struct {
		path string
		ok   bool
	}
	ch := make(chan answer, 1)
	j.setWaiting(gen, "Choose where to save")
	defer j.setWaiting(gen, "")
	m.mu.Lock()
	id := j.it.ID
	m.mu.Unlock()
	m.cfg.AskSave(SaveRequest{ID: id, Dir: dir, Name: name, Reply: func(p string, ok bool) {
		select {
		case ch <- answer{p, ok}:
		default:
		}
	}})
	select {
	case a := <-ch:
		if !a.ok {
			return "", false, nil
		}
		p := filepath.Clean(a.path)
		if !filepath.IsAbs(p) || strings.ContainsRune(p, 0) || len(p) > 4096 {
			return "", false, errors.New("Invalid path")
		}
		return p, true, nil
	case <-ctx.Done():
		return "", false, context.Canceled
	}
}

// openPartial opens the partial file for writing at offset (truncating
// what lies beyond).
func openPartial(tmp string, offset int64) (*os.File, error) {
	if tmp == "" {
		return nil, errors.New("no file")
	}
	fi, err := os.Lstat(tmp)
	if errors.Is(err, os.ErrNotExist) && offset == 0 {
		// the partial file was deleted meanwhile: start over in a new one
		return os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, 0o644)
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file: " + filepath.Base(tmp))
	}
	if offset > fi.Size() {
		// the caller would write a range at the wrong place
		return nil, errors.New("the partial file is shorter than recorded")
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|oNoFollow, 0)
	if err != nil {
		return nil, err
	}
	if err := f.Truncate(offset); err != nil {
		f.Close()
		return nil, err
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// finishFile moves tmp to dir/name (or a unique variant) and returns the
// final path.
func (m *Manager) finishFile(tmp, dir, name string, overwrite bool, j *job) (string, error) {
	// the directory must still be the one checked when the download
	// started (not replaced by a symlink meanwhile)
	if canonical(dir) != dir {
		return "", errors.New("the download folder changed")
	}
	target := filepath.Join(dir, name)
	if overwrite {
		if err := os.Rename(tmp, target); err != nil {
			return "", err
		}
		return target, nil
	}
	for try := 0; try < 8; try++ {
		err := linkFile(tmp, target)
		if err == nil {
			os.Remove(tmp)
			return target, nil
		}
		if !errors.Is(err, os.ErrExist) {
			// no hard links on this file system (FAT, some network
			// shares): an atomic no-replace rename, or an exclusive
			// create plus copy (moveNoReplace). Never check-then-rename:
			// a file created in between would be replaced.
			if err = moveNoReplace(tmp, target); err == nil {
				return target, nil
			}
		}
		if errors.Is(err, os.ErrExist) {
			// the name was taken meanwhile: another unique name
			m.mu.Lock()
			delete(m.reserved, pathKey(target))
			res := make(map[string]bool, len(m.reserved))
			for k := range m.reserved {
				res[k] = true
			}
			m.mu.Unlock()
			n := UniqueName(name, func(n string) bool {
				p := filepath.Join(dir, n)
				return res[pathKey(p)] || lexists(p) || lexists(p+partialExt)
			})
			target = filepath.Join(dir, n)
			m.mu.Lock()
			m.reserved[pathKey(target)] = true
			j.it.Name, j.it.Path = n, target
			m.mu.Unlock()
			continue
		}
		return "", err
	}
	return "", errors.New("could not name the file")
}

// linkFile is os.Link (tests simulate file systems without hard links).
var linkFile = os.Link

// unreserveLocked releases the paths reserved by j.
func (m *Manager) unreserveLocked(j *job) {
	if j.it.Path != "" {
		delete(m.reserved, pathKey(j.it.Path))
		delete(m.reserved, pathKey(j.it.Path+partialExt))
	}
	if j.tmp != "" {
		delete(m.reserved, pathKey(j.tmp))
	}
}

// suggestedNameAllowed reports whether the download attribute's name
// may name resp. As in Chromium, the attribute is honoured for
// same-origin responses only: when a redirect leaves the initiator's
// origin the suggested name is dropped and the response names the file
// (Content-Disposition, URL), so a page cannot choose the extension of
// another origin's content (reflected file download). data: bodies keep
// it; a blob: URL must have the initiator's origin. A name suggested by
// the browser itself (no initiator: the PDF viewer's Save) always
// applies.
func suggestedNameAllowed(req *Request, resp *netload.Response) bool {
	if req.Suggested == "" {
		return false
	}
	if req.Initiator == nil && req.InitiatorOrigin == "" {
		return true
	}
	urls := resp.URLList
	if len(urls) == 0 {
		urls = []*url.URL{resp.URL}
	}
	org := initiatorOrigin(req)
	for _, u := range urls {
		if u == nil {
			return false
		}
		if strings.EqualFold(u.Scheme, "data") {
			continue
		}
		if org == "" || webOrigin(u) != org {
			return false
		}
	}
	return true
}

// insecureDownload reports Chromium's insecure (mixed content) download:
// started by a secure page, delivered over an insecure URL (any URL of
// the redirect chain).
func insecureDownload(initiator *url.URL, resp *netload.Response) bool {
	if initiator == nil || !trustworthy(initiator) || initiator.Scheme == "file" || initiator.Scheme == "data" {
		return false
	}
	if strings.EqualFold(initiator.Scheme, "http") {
		return false // localhost pages: not a secure context that matters here
	}
	urls := resp.URLList
	if len(urls) == 0 && resp.URL != nil {
		urls = []*url.URL{resp.URL}
	}
	for _, u := range urls {
		if u != nil && !trustworthy(u) {
			return true
		}
	}
	return false
}

// trustworthy is "potentially trustworthy URL" (Secure Contexts).
func trustworthy(u *url.URL) bool {
	switch strings.ToLower(u.Scheme) {
	case "https", "wss", "file", "data", "about":
		return true
	case "blob":
		inner, err := url.Parse(u.Opaque)
		if err != nil || inner == nil || u.Opaque == "" {
			inner, err = url.Parse(strings.TrimPrefix(u.String(), "blob:"))
			if err != nil {
				return false
			}
		}
		return inner.Scheme != "blob" && trustworthy(inner)
	case "http", "ws":
		h := strings.ToLower(u.Hostname())
		if h == "localhost" || strings.HasSuffix(h, ".localhost") {
			return true
		}
		if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
			return true
		}
	}
	return false
}
