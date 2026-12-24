package text

import (
	"io"
	"os"
	"sync"
)

// Large system color fonts: Apple Color Emoji (macOS 26) is a 192 MB
// collection, nearly all of it one shared sbix table, far over the
// in-memory limit maxFontBytes (64 MiB), which stays as it is for web
// fonts and everything else read into memory. For trusted system fonts
// only (faces found by the system font scan, never @font-face data or
// anything from the network), the big bitmap tables (lazyTableTags) are
// left in the file: the face is loaded as a standalone sfnt built from
// its other tables (extractLazySFNT), and sbix/CBDT glyph records are
// read per glyph with ReadAt (otcolor.ParseSbixAt, ParseCBDTAt), then
// decoded once into the bitmap glyph cache (colorglyph.go).
//
// ReadAt rather than mmap: it works the same on every OS, a file that is
// truncated or replaced while we run gives short reads (missing glyphs)
// instead of SIGBUS, and a replaced file keeps being read through the
// open descriptor (the old inode) on Unix. The file stays open for the
// face's lifetime; FontDB keeps loaded system faces for the process
// lifetime, so in practice that is one descriptor per lazily loaded
// face (Apple Color Emoji: one), closed by the os.File cleanup if the
// face is ever collected.
//
// The lazy path is used only when the face does not fit in memory as a
// whole; fonts that fit (Noto Color Emoji, ~10 MB of CBDT) load as
// before.

// lazyTableTags are the tables that may stay in the file.
var lazyTableTags = [...]string{"sbix", "CBDT"}

// maxLazyTableBytes bounds one lazily read table (the file itself is
// bounded by maxContainerBytes at scan time).
const maxLazyTableBytes = 1 << 30

func isLazyTag(tag string) bool {
	for _, t := range lazyTableTags {
		if t == tag {
			return true
		}
	}
	return false
}

// lazyTables are the tables of a face left in its font file.
type lazyTables struct {
	file   *lazyFile
	tables map[string]tableRec // absolute offsets within the file
}

// has reports whether tag is one of the lazy tables (lt may be nil).
func (lt *lazyTables) has(tag string) bool {
	if lt == nil {
		return false
	}
	_, ok := lt.tables[tag]
	return ok
}

// section returns a table-relative reader for tag and its length.
func (lt *lazyTables) section(tag string) (io.ReaderAt, int64, bool) {
	if lt == nil {
		return nil, 0, false
	}
	t, ok := lt.tables[tag]
	if !ok {
		return nil, 0, false
	}
	return io.NewSectionReader(lt.file, int64(t.off), int64(t.length)), int64(t.length), true
}

// lazyFile is a font file opened on first read and kept open.
type lazyFile struct {
	path string
	size int64 // size when the face was loaded: reads stay below it

	mu  sync.Mutex
	f   *os.File
	err error
}

func (lf *lazyFile) open() (*os.File, error) {
	lf.mu.Lock()
	defer lf.mu.Unlock()
	if lf.f == nil && lf.err == nil {
		lf.f, lf.err = os.Open(lf.path)
	}
	return lf.f, lf.err
}

// ReadAt implements io.ReaderAt (safe for concurrent use: pread).
func (lf *lazyFile) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off > lf.size || int64(len(p)) > lf.size-off {
		return 0, io.EOF
	}
	f, err := lf.open()
	if err != nil {
		return 0, err
	}
	return f.ReadAt(p, off)
}

// residentSize is extractedSize without the tables that may stay in the
// file (lazyTableTags, when each is within maxLazyTableBytes).
func residentSize(d *sfntDir) int64 {
	n := int64(12 + 16*len(d.tables))
	for tag, t := range d.tables {
		if isLazyTag(tag) && int64(t.length) <= maxLazyTableBytes {
			continue
		}
		n += (int64(t.length) + 3) &^ 3
	}
	return n
}

// extractLazySFNT builds a standalone sfnt from font idx of the file at
// path (a collection member or a plain sfnt) without its lazy tables,
// which it returns as lazyTables. It fails with errFontTooLarge when the
// remaining tables exceed max.
func extractLazySFNT(path string, r io.ReaderAt, size int64, idx int, max int64) ([]byte, *lazyTables, error) {
	ver, err := sfntVersionAt(r, size, idx)
	if err != nil {
		return nil, nil, err
	}
	d, err := openDir(r, size, idx)
	if err != nil {
		return nil, nil, err
	}
	if residentSize(d) > max {
		return nil, nil, errFontTooLarge
	}
	lt := &lazyTables{file: &lazyFile{path: path, size: size}, tables: map[string]tableRec{}}
	tables := make(map[string][]byte, len(d.tables))
	for tag, t := range d.tables {
		if isLazyTag(tag) && int64(t.length) <= maxLazyTableBytes {
			lt.tables[tag] = t // openDir checked off+length <= size
			continue
		}
		b, err := readAt(r, size, int64(t.off), int(t.length))
		if err != nil {
			return nil, nil, err
		}
		tables[tag] = b
	}
	if len(lt.tables) == 0 {
		lt = nil
	}
	return buildSFNT(ver, tables), lt, nil
}
