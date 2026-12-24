package darwin

// File dialog helpers (no build tag: unit-tested on every OS); the
// NSOpenPanel/NSSavePanel code is in filedialog_darwin.go.

import (
	"path/filepath"
	"strings"
	"sync"

	"browser/platform/internal/ptypes"
)

// panelExtensions returns the file name extensions ("pdf", "tar.gz")
// allowed by filters, for NSSavePanel.allowedFileTypes. nil means any
// file: no filters, or a pattern that is not "*.ext" (NSOpenPanel has no
// type choice, so one catch-all pattern allows everything).
func panelExtensions(filters []ptypes.FileFilter) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range filters {
		for _, p := range f.Patterns {
			ext, ok := strings.CutPrefix(strings.TrimSpace(p), "*.")
			if !ok || ext == "" || strings.ContainsAny(ext, "*?[]/\\ \x00") || len(ext) > 32 {
				return nil
			}
			ext = strings.ToLower(ext)
			if !seen[ext] && len(out) < 256 {
				seen[ext] = true
				out = append(out, ext)
			}
		}
	}
	return out
}

// cleanDialogPaths keeps the absolute paths of a dialog's result (at
// most MaxDragFiles), cleaned.
func cleanDialogPaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" || len(p) > 4096 || !filepath.IsAbs(p) || strings.ContainsRune(p, 0) {
			continue
		}
		if len(out) >= ptypes.MaxDragFiles {
			break
		}
		out = append(out, filepath.Clean(p))
	}
	return out
}

// dialogSet tracks a window's open dialogs, so that each reply runs
// exactly once: when the panel ends, or as a cancellation when the
// window closes first.
type dialogSet struct {
	mu     sync.Mutex
	next   int
	open   map[int]func() // cancel functions
	closed bool
}

// add registers a dialog; done must be called when it ends (false: the
// window is closed, do not show it).
func (s *dialogSet) add(cancel func()) (done func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, false
	}
	if s.open == nil {
		s.open = map[int]func(){}
	}
	s.next++
	id := s.next
	s.open[id] = cancel
	return func() {
		s.mu.Lock()
		delete(s.open, id)
		s.mu.Unlock()
	}, true
}

// closeAll cancels every open dialog (the window is closing).
func (s *dialogSet) closeAll() {
	s.mu.Lock()
	s.closed = true
	fns := make([]func(), 0, len(s.open))
	for _, f := range s.open {
		fns = append(fns, f)
	}
	s.open = nil
	s.mu.Unlock()
	for _, f := range fns {
		f()
	}
}

// onceReply wraps a reply so that only its first call runs, on a new
// goroutine (never inside the caller: AppKit callbacks and the window's
// own calls must not run application code).
func onceReply[T any](reply func(T, error)) func(T, error) {
	var once sync.Once
	return func(v T, err error) {
		once.Do(func() { go reply(v, err) })
	}
}
