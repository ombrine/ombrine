//go:build linux || ios

package android

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"browser/internal/androidenv"
	"browser/platform/internal/hostsvc"
	"browser/platform/internal/ptypes"
)

// File dialogs through the Storage Access Framework. The shell runs
// ACTION_OPEN_DOCUMENT and sends the picked documents as fds; Go copies
// them into the app's cache (uploads read paths) and replies with the
// copies' paths. Save dialogs are not offered yet (downloads go to
// MediaStore, phase 7 in android/README.md): the ui falls back to its
// own dialog.

// maxUploadBytes bounds one picked file's copy.
const maxUploadBytes = 4 << 30

// OpenFileDialog shows the system document picker.
func (w *Window) OpenFileDialog(opts ptypes.OpenFileOptions, reply func([]string, error)) {
	if opts.Directory {
		go reply(nil, ptypes.ErrNoFileDialog) // SAF trees have no fd
		return
	}
	var mimes []string
	for _, f := range opts.Filters {
		for _, m := range f.MIME {
			if len(mimes) < 32 && validMIME(m) {
				mimes = append(mimes, m)
			}
		}
		for _, p := range f.Patterns {
			if t := mime.TypeByExtension(strings.TrimPrefix(p, "*")); t != "" && len(mimes) < 32 {
				if i := strings.IndexByte(t, ';'); i >= 0 {
					t = t[:i]
				}
				mimes = append(mimes, t)
			}
		}
	}
	var flags uint32
	if opts.Multiple {
		flags |= 1
	}
	go func() {
		r, fds, err := w.c.request(reqOpenFiles, flags, mimes, 0)
		if err != nil {
			reply(nil, err)
			return
		}
		if err := replyErr(r); err != nil {
			closeFDs(fds)
			if errors.Is(err, errCancelled) {
				reply(nil, nil)
			} else {
				reply(nil, err)
			}
			return
		}
		if len(fds) != len(r.items) {
			closeFDs(fds)
			reply(nil, errProto)
			return
		}
		paths, err := w.copyUploads(r.items, fds)
		reply(paths, err)
	}()
}

// SaveFileDialog is not offered (see above).
func (w *Window) SaveFileDialog(opts ptypes.SaveFileOptions, reply func(string, error)) {
	go reply("", ptypes.ErrNoFileDialog)
}

func validMIME(m string) bool {
	if len(m) > 100 || strings.Count(m, "/") != 1 {
		return false
	}
	for i := 0; i < len(m); i++ {
		c := m[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("/*.+-_", c) >= 0) {
			return false
		}
	}
	return true
}

// copyUploads copies picked documents into a fresh cache directory,
// under their display names (sanitised). Every fd is closed.
func (w *Window) copyUploads(names []string, fds []int) ([]string, error) {
	base := w.opts.CacheDir
	if base == "" {
		base = androidenv.CacheDir()
	}
	if base == "" {
		base = os.TempDir()
	}
	w.mu.Lock()
	w.uploadSeq++
	dir := filepath.Join(base, "uploads", fmt.Sprintf("%d-%d", time.Now().UnixNano(), w.uploadSeq))
	w.mu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		closeFDs(fds)
		return nil, err
	}
	var paths []string
	used := map[string]bool{}
	for i, fd := range fds {
		f, err := fileFD(fd, "upload")
		if err != nil {
			closeFDs(fds[i+1:])
			return nil, err
		}
		name := safeName(names[i])
		for n := 2; used[name]; n++ {
			name = fmt.Sprintf("%d-%s", n, safeName(names[i]))
		}
		used[name] = true
		p := filepath.Join(dir, name)
		err = copyCapped(p, f)
		f.Close()
		if err != nil {
			closeFDs(fds[i+1:])
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, nil
}

// safeName makes a document's display name a plain file name.
func safeName(s string) string {
	s = strings.ToValidUTF8(s, "_")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == ':' {
			return '_'
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	s = strings.TrimLeft(s, ".")
	if len(s) > 200 {
		ext := filepath.Ext(s)
		if len(ext) > 20 {
			ext = ""
		}
		s = clipUTF8(s, 200-len(ext)) + ext
	}
	if s == "" {
		s = "file"
	}
	return s
}

func copyCapped(path string, src io.Reader) error {
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(dst, io.LimitReader(src, maxUploadBytes+1))
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxUploadBytes {
		err = errors.New("android: picked file too large")
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}

// Services for hostsvc (keyring, notifications, opening things).

func (w *Window) inProcessHost() *hostsvc.Host {
	name := w.opts.KeyringName
	if name == "" {
		name = "iOS Keychain"
	}
	return &hostsvc.Host{
		Keyring:   keystore{w: w, name: name},
		Opener:    opener{w},
		Languages: w.opts.Languages,
	}
}

// keystore wraps the vault key with a non-exportable key in the host
// credential store (Android Keystore or iOS Keychain), held by the shell.
type keystore struct {
	w    *Window
	name string
}

func (k keystore) Name() string {
	if k.name != "" {
		return k.name
	}
	return "Android Keystore"
}

func (k keystore) Protect(id string, key []byte) ([]byte, error) {
	return k.call(reqProtect, id, key)
}

func (k keystore) Unprotect(id string, blob []byte) ([]byte, error) {
	return k.call(reqUnprotect, id, blob)
}

func (k keystore) call(kind uint32, id string, data []byte) ([]byte, error) {
	if id == "" || len(id) > 64 || len(data) == 0 || len(data) > 4096 {
		return nil, errors.New("android: bad keystore request")
	}
	r, fds, err := k.w.c.request(kind, 0, []string{id, string(data)}, 15*time.Second)
	closeFDs(fds)
	if err != nil {
		return nil, err
	}
	if err := replyErr(r); err != nil {
		return nil, err
	}
	if len(r.items) != 1 || len(r.items[0]) == 0 || len(r.items[0]) > 8192 {
		return nil, errProto
	}
	return []byte(r.items[0]), nil
}

// notifier posts notifications through the shell's
// NotificationManager.
type notifier struct{ w *Window }

func (n notifier) Notify(title, body, source string, silent bool, events func(int)) (func(), error) {
	w := n.w
	w.notifMu.Lock()
	if len(w.notifEvs) >= 256 {
		w.notifMu.Unlock()
		return nil, errors.New("android: too many notifications")
	}
	w.notifID++
	id := w.notifID
	if events != nil {
		w.notifEvs[id] = events
	}
	w.notifMu.Unlock()
	var flags uint32
	if silent {
		flags |= 1
	}
	if !w.c.send(gNotify, new(enc).u32(id).u32(flags).str(clipUTF8(title, 1000)).str(clipUTF8(body, 4000)).str(clipUTF8(source, 300)).b) {
		w.forgetNotif(id)
		return nil, errClosed
	}
	return func() {
		if w.forgetNotif(id) || events == nil {
			w.c.send(gNotifyDone, new(enc).u32(id).b)
		}
	}, nil
}

// forgetNotif drops a notification's callback; it reports whether it
// was still registered.
func (w *Window) forgetNotif(id uint32) bool {
	w.notifMu.Lock()
	defer w.notifMu.Unlock()
	_, ok := w.notifEvs[id]
	delete(w.notifEvs, id)
	return ok
}

func (w *Window) notifyEvent(id uint32, ev int) {
	if ev != hostsvc.NotifyClicked && ev != hostsvc.NotifyClosed && ev != hostsvc.NotifyFailed {
		return
	}
	w.notifMu.Lock()
	fn := w.notifEvs[id]
	if ev != hostsvc.NotifyClicked {
		delete(w.notifEvs, id) // no event follows Closed or Failed
	}
	w.notifMu.Unlock()
	if fn != nil {
		go fn(ev)
	}
}

// opener hands files, URIs and text to other apps.
type opener struct{ w *Window }

// errNoApp: no installed app views the file's type (a .zip on a phone
// without an archive app); the download UIs show it.
var errNoApp = errors.New("no app can open this file")

// openFileTimeout bounds the shell's answer, which comes before the copy.
const openFileTimeout = 10 * time.Second

// refusedOpenExts are Android package and executable types that must not
// be handed to external handlers via ACTION_VIEW.
var refusedOpenExts = map[string]bool{
	".apk": true, ".aab": true, ".xapk": true, ".apks": true,
	".dex": true, ".odex": true, ".vdex": true, ".so": true, ".jar": true,
}

// OpenFile sends an fd of a regular file with its MIME type and name.
// The shell answers at once whether an app views that type, then copies
// the file into its cache and opens it with ACTION_VIEW through its own
// content provider (other apps cannot read our files).
func (o opener) OpenFile(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(path) > 4096 {
		return errors.New("android: bad path")
	}
	if ext := strings.ToLower(filepath.Ext(path)); refusedOpenExts[ext] {
		return errors.New("android: refusing to open executable or package file")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return errors.New("android: not a regular file")
	}
	t := mime.TypeByExtension(filepath.Ext(path))
	if i := strings.IndexByte(t, ';'); i >= 0 {
		t = t[:i]
	}
	if t == "" {
		t = "application/octet-stream"
	}
	r, fds, err := o.w.c.request(reqOpenFile, 0, []string{t, safeName(filepath.Base(path))}, openFileTimeout, int(f.Fd()))
	closeFDs(fds)
	if err != nil {
		return err
	}
	if r.status == replyNotFound {
		return errNoApp
	}
	return replyErr(r)
}

// publisher copies finished downloads into MediaStore Downloads (through
// the shell, which owns the ContentResolver).
type publisher struct{ w *Window }

// publishTimeout bounds one copy (a few GB on slow flash).
const publishTimeout = 30 * time.Minute

func (p publisher) PublishDownload(path, name, mimeType string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || len(path) > 4096 {
		return errors.New("android: bad path")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return errors.New("android: not a regular file")
	}
	if name == "" {
		name = filepath.Base(path)
	}
	if !validMIME(mimeType) {
		mimeType = ""
	}
	r, fds, err := p.w.c.request(reqDownload, 0, []string{safeName(name), mimeType}, publishTimeout, int(f.Fd()))
	closeFDs(fds)
	if err != nil {
		return err
	}
	return replyErr(r)
}

// openSchemes are the URI schemes other apps may be asked to open.
var openSchemes = map[string]bool{"mailto": true, "tel": true, "sms": true, "smsto": true, "geo": true, "market": true, "http": true, "https": true}

func (o opener) OpenURI(uri string) error {
	if len(uri) == 0 || len(uri) > 8192 {
		return errors.New("android: URI scheme not handed to other apps")
	}
	for i := 0; i < len(uri); i++ {
		if uri[i] < 0x20 || uri[i] == 0x7f {
			return errors.New("android: URI scheme not handed to other apps")
		}
	}
	u, err := url.Parse(uri)
	if err != nil || !openSchemes[strings.ToLower(u.Scheme)] {
		return errors.New("android: URI scheme not handed to other apps")
	}
	if !o.w.c.send(gOpenURI, new(enc).str(uri).b) {
		return errClosed
	}
	return nil
}

func (o opener) Share(title, text string) error {
	if !o.w.c.send(gShare, new(enc).str(clipUTF8(title, 1000)).str(clipUTF8(text, 64<<10)).b) {
		return errClosed
	}
	return nil
}
