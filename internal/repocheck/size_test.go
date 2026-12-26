package repocheck

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// maxFileSize is the largest tracked file allowed without an entry in
// largeFileAllow. The largest files today are Wasm spec test scripts of
// about 1.6 MB.
const maxFileSize = 2 << 20

// largeFileAllow lists tracked files allowed above maxFileSize, with the
// reason. Keep it short: large data belongs outside the repository, or
// compressed.
var largeFileAllow = map[string]string{}

func TestNoLargeFiles(t *testing.T) {
	root, err := moduleRoot()
	if err != nil {
		t.Skip(err)
	}
	gitDir, err := findGitDir(root)
	if err != nil {
		t.Skipf("no git working copy: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(gitDir, "index"))
	if err != nil {
		t.Skipf("no git index: %v", err)
	}
	entries, err := parseIndex(data)
	if err != nil {
		t.Fatalf("reading the git index: %v", err)
	}
	if len(entries) == 0 {
		t.Skip("empty git index")
	}
	t.Logf("%d tracked files checked", len(entries))
	for _, e := range entries {
		size := e.size
		// The index stores st_size truncated to 32 bits; check the file
		// itself when it is in the working tree.
		if fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(e.path))); err == nil && fi.Mode().IsRegular() {
			size = fi.Size()
		}
		if size <= maxFileSize {
			continue
		}
		if _, ok := largeFileAllow[e.path]; ok {
			continue
		}
		t.Errorf("%s is %d bytes, over the %d-byte limit for tracked files: keep it out of the repository, compress it, or add it to largeFileAllow with a reason", e.path, size, maxFileSize)
	}
}

// moduleRoot finds the directory holding go.mod, from the test's working
// directory (the package directory) upwards.
func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for i := 0; i < 64; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", errors.New("go.mod not found")
}

// findGitDir returns root's git directory: root/.git, or the directory a
// .git file points to ("gitdir: ..." in worktrees and submodules).
func findGitDir(root string) (string, error) {
	p := filepath.Join(root, ".git")
	fi, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if fi.IsDir() {
		return p, nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(string(b))
	dir, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return "", fmt.Errorf("%s: not a gitdir file", p)
	}
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	return dir, nil
}

type indexEntry struct {
	path string
	size int64
}

// parseIndex reads the entries of a git index file, versions 2 to 4
// (https://git-scm.com/docs/index-format). Extensions after the entries
// are ignored.
func parseIndex(b []byte) ([]indexEntry, error) {
	if len(b) < 12 || string(b[:4]) != "DIRC" {
		return nil, errors.New("not a git index")
	}
	version := binary.BigEndian.Uint32(b[4:8])
	if version < 2 || version > 4 {
		return nil, fmt.Errorf("unsupported index version %d", version)
	}
	n := binary.BigEndian.Uint32(b[8:12])
	if n > 10_000_000 {
		return nil, fmt.Errorf("implausible entry count %d", n)
	}
	const fixed = 62 // ctime..flags
	off := 12
	prev := ""
	entries := make([]indexEntry, 0, min(int(n), len(b)/fixed))
	for i := uint32(0); i < n; i++ {
		start := off
		if off+fixed > len(b) {
			return nil, errors.New("truncated entry")
		}
		size := int64(binary.BigEndian.Uint32(b[off+36 : off+40]))
		flags := binary.BigEndian.Uint16(b[off+60 : off+62])
		off += fixed
		if flags&0x4000 != 0 { // extended flags (version 3+)
			if version < 3 || off+2 > len(b) {
				return nil, errors.New("bad extended flags")
			}
			off += 2
		}
		var path string
		if version == 4 {
			// The path is stored as the number of bytes to remove from
			// the end of the previous path (a varint) and a NUL-terminated
			// suffix; there is no padding.
			strip, k := readOffsetVarint(b[off:])
			if k <= 0 || strip > uint64(len(prev)) {
				return nil, errors.New("bad path prefix")
			}
			off += k
			end := bytes.IndexByte(b[off:], 0)
			if end < 0 {
				return nil, errors.New("unterminated path")
			}
			path = prev[:len(prev)-int(strip)] + string(b[off:off+end])
			off += end + 1
		} else {
			end := bytes.IndexByte(b[off:], 0)
			if end < 0 {
				return nil, errors.New("unterminated path")
			}
			path = string(b[off : off+end])
			// Entries are padded with 1 to 8 NULs to a multiple of 8
			// bytes from the entry's start.
			entryLen := (off - start + end + 8) &^ 7
			off = start + entryLen
			if off > len(b) {
				return nil, errors.New("truncated padding")
			}
		}
		prev = path
		entries = append(entries, indexEntry{path: path, size: size})
	}
	return entries, nil
}

// readOffsetVarint decodes git's offset varint (index v4 path prefixes):
// big-endian 7-bit groups where every continuation adds one. It returns
// the value and the bytes used, or k <= 0 on bad input.
func readOffsetVarint(b []byte) (v uint64, k int) {
	if len(b) == 0 {
		return 0, 0
	}
	c := b[0]
	v = uint64(c & 0x7f)
	k = 1
	for c&0x80 != 0 {
		if k >= len(b) || k >= 9 {
			return 0, -1
		}
		c = b[k]
		k++
		v = ((v + 1) << 7) | uint64(c&0x7f)
	}
	return v, k
}

func TestParseIndexRejectsGarbage(t *testing.T) {
	for _, b := range [][]byte{
		nil,
		[]byte("DIRC"),
		[]byte("DIRC\x00\x00\x00\x09\x00\x00\x00\x01"),
		[]byte("DIRC\x00\x00\x00\x02\x00\x00\x00\x01short"),
		[]byte("DIRC\x00\x00\x00\x02\xff\xff\xff\xff"),
	} {
		if _, err := parseIndex(b); err == nil {
			t.Errorf("parseIndex(%q): no error", b)
		}
	}
}

func FuzzParseIndex(f *testing.F) {
	f.Add([]byte("DIRC\x00\x00\x00\x02\x00\x00\x00\x00"))
	f.Add([]byte("DIRC\x00\x00\x00\x04\x00\x00\x00\x01"))
	f.Fuzz(func(t *testing.T, b []byte) {
		parseIndex(b) // must not panic or hang
	})
}
