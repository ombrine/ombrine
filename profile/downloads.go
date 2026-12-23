package profile

import (
	"path/filepath"
	"sync"
)

// Download history: the download manager (package download) keeps its
// list of downloads as one JSON document, opaque here, in downloads.json
// in the profile directory (atomic writes, read back with a size limit).
// A private profile keeps it in memory only.

// maxDownloadHistoryFile bounds downloads.json when it is read back.
const maxDownloadHistoryFile = 8 << 20

// DownloadHistory stores the download manager's state document.
type DownloadHistory struct {
	path string // "" in memory

	mu  sync.Mutex
	mem []byte
}

// DownloadHistory returns the profile's download history store. The
// caller (one download manager per profile) debounces its saves.
func (p *Profile) DownloadHistory() *DownloadHistory {
	if p.dir == "" {
		return &DownloadHistory{}
	}
	return &DownloadHistory{path: filepath.Join(p.dir, "downloads.json")}
}

// InMemory reports whether nothing is written to disk.
func (h *DownloadHistory) InMemory() bool { return h.path == "" }

// Load returns the stored document (nil if none, unreadable or too large).
func (h *DownloadHistory) Load() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.path == "" {
		return append([]byte(nil), h.mem...)
	}
	b, err := readFileLimited(h.path, maxDownloadHistoryFile)
	if err != nil {
		return nil
	}
	return b
}

// Save replaces the stored document.
func (h *DownloadHistory) Save(data []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.path == "" {
		h.mem = append(h.mem[:0], data...)
		return nil
	}
	if len(data) > maxDownloadHistoryFile {
		return errTooLargeHistory
	}
	return writeFileAtomic(h.path, data)
}

type profileError string

func (e profileError) Error() string { return string(e) }

const errTooLargeHistory = profileError("profile: download history too large")

// DiskFree reports the bytes available to unprivileged users on the file
// system holding path (downloads check it before writing); ok is false
// when it cannot be determined.
func DiskFree(path string) (free int64, ok bool) {
	_, free, ok = diskSpace(path)
	return free, ok
}
