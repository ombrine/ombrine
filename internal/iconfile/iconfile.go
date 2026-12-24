// Package iconfile writes and reads the icon containers of the desktop
// platforms from PNG images: Windows .ico (PNG entries), macOS .icns (PNG
// entries) and the Windows resource object (.syso) that gives an
// executable its file icon (winres.go). The readers are bounded and meant
// for checking what the writers produced (tests, cmd/mkicons -check);
// they never panic on malformed input.
package iconfile

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image/png"
)

// Image is one square icon image stored as PNG data.
type Image struct {
	Size int    // width and height in pixels
	PNG  []byte // PNG file data
}

// Limits of the readers and writers.
const (
	maxEntries   = 64
	maxImageData = 16 << 20
)

// pngSize returns the dimensions in a PNG's IHDR chunk.
func pngSize(b []byte) (w, h int, err error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return 0, 0, fmt.Errorf("iconfile: %w", err)
	}
	return cfg.Width, cfg.Height, nil
}

func checkImages(imgs []Image, maxSize int) error {
	if len(imgs) == 0 || len(imgs) > maxEntries {
		return fmt.Errorf("iconfile: %d images", len(imgs))
	}
	for _, im := range imgs {
		if im.Size < 1 || im.Size > maxSize {
			return fmt.Errorf("iconfile: bad size %d", im.Size)
		}
		if len(im.PNG) > maxImageData {
			return errors.New("iconfile: image too large")
		}
		w, h, err := pngSize(im.PNG)
		if err != nil {
			return err
		}
		if w != im.Size || h != im.Size {
			return fmt.Errorf("iconfile: PNG is %dx%d, entry says %d", w, h, im.Size)
		}
	}
	return nil
}

// --- ICO ---

// EncodeICO returns a .ico file holding the images as PNG entries (read
// by Windows Vista and later at every size), at most 256 pixels each.
func EncodeICO(imgs []Image) ([]byte, error) {
	if err := checkImages(imgs, 256); err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	out := make([]byte, 0, 6+16*len(imgs))
	out = le.AppendUint16(out, 0) // reserved
	out = le.AppendUint16(out, 1) // type: icon
	out = le.AppendUint16(out, uint16(len(imgs)))
	off := 6 + 16*len(imgs)
	for _, im := range imgs {
		out = append(out, icoDim(im.Size), icoDim(im.Size), 0, 0)
		out = le.AppendUint16(out, 1)  // planes
		out = le.AppendUint16(out, 32) // bits per pixel
		out = le.AppendUint32(out, uint32(len(im.PNG)))
		out = le.AppendUint32(out, uint32(off))
		off += len(im.PNG)
	}
	for _, im := range imgs {
		out = append(out, im.PNG...)
	}
	return out, nil
}

// icoDim is the one-byte width/height of an icon directory entry (0 = 256).
func icoDim(n int) byte {
	if n >= 256 {
		return 0
	}
	return byte(n)
}

// ParseICO reads a .ico file written with PNG entries. Entries holding
// BMP data are returned with their declared size and a nil PNG.
func ParseICO(b []byte) ([]Image, error) {
	le := binary.LittleEndian
	if len(b) < 6 || le.Uint16(b) != 0 || le.Uint16(b[2:]) != 1 {
		return nil, errors.New("iconfile: not an icon file")
	}
	n := int(le.Uint16(b[4:]))
	if n == 0 || n > maxEntries || len(b) < 6+16*n {
		return nil, errors.New("iconfile: bad icon directory")
	}
	var out []Image
	for i := range n {
		e := b[6+16*i:]
		size := int(e[0])
		if size == 0 {
			size = 256
		}
		ln, off := int64(le.Uint32(e[8:])), int64(le.Uint32(e[12:]))
		if ln <= 0 || ln > maxImageData || off < int64(6+16*n) || off+ln > int64(len(b)) {
			return nil, fmt.Errorf("iconfile: entry %d out of bounds", i)
		}
		data := b[off : off+ln]
		im := Image{Size: size}
		if bytes.HasPrefix(data, pngMagic) {
			im.PNG = data
		}
		out = append(out, im)
	}
	return out, nil
}

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

// --- ICNS ---

// ICNSTypes maps each PNG-capable icns entry type to its pixel size:
// icp4/icp5 (16, 32), ic07–ic10 (128, 256, 512, 1024 = 512@2x) and the
// @2x types ic11–ic14 (32, 64, 256, 512).
var ICNSTypes = []struct {
	Type string
	Size int
}{
	{"icp4", 16}, {"icp5", 32}, {"ic11", 32}, {"ic12", 64}, {"ic07", 128},
	{"ic13", 256}, {"ic08", 256}, {"ic14", 512}, {"ic09", 512}, {"ic10", 1024},
}

// EncodeICNS returns an .icns file with a PNG entry for every type in
// ICNSTypes whose size png returns data for (nil skips the type).
func EncodeICNS(png func(size int) []byte) ([]byte, error) {
	var imgs []Image
	var types []string
	for _, t := range ICNSTypes {
		if p := png(t.Size); p != nil {
			imgs = append(imgs, Image{Size: t.Size, PNG: p})
			types = append(types, t.Type)
		}
	}
	if err := checkImages(imgs, 1024); err != nil {
		return nil, err
	}
	be := binary.BigEndian
	total := 8
	for _, im := range imgs {
		total += 8 + len(im.PNG)
	}
	out := make([]byte, 0, total)
	out = append(out, "icns"...)
	out = be.AppendUint32(out, uint32(total))
	for i, im := range imgs {
		out = append(out, types[i]...)
		out = be.AppendUint32(out, uint32(8+len(im.PNG)))
		out = append(out, im.PNG...)
	}
	return out, nil
}

// ICNSEntry is one element of an .icns file.
type ICNSEntry struct {
	Type string
	Data []byte
}

// ParseICNS splits an .icns file into its entries.
func ParseICNS(b []byte) ([]ICNSEntry, error) {
	be := binary.BigEndian
	if len(b) < 8 || string(b[:4]) != "icns" {
		return nil, errors.New("iconfile: not an icns file")
	}
	total := int64(be.Uint32(b[4:]))
	if total != int64(len(b)) {
		return nil, fmt.Errorf("iconfile: icns length %d, file has %d bytes", total, len(b))
	}
	var out []ICNSEntry
	for p := 8; p < len(b); {
		if len(out) >= maxEntries {
			return nil, errors.New("iconfile: too many icns entries")
		}
		if len(b)-p < 8 {
			return nil, errors.New("iconfile: truncated icns entry")
		}
		ln := int(be.Uint32(b[p+4:]))
		if ln < 8 || ln > len(b)-p {
			return nil, errors.New("iconfile: bad icns entry length")
		}
		out = append(out, ICNSEntry{Type: string(b[p : p+4]), Data: b[p+8 : p+ln]})
		p += ln
	}
	return out, nil
}
