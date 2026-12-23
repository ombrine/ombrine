package engine

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// bigWOFF wraps sfnt in a WOFF 1.0 file with an extra table of extra
// mostly-zero bytes: tiny on the wire, large once decoded. claim, if not
// zero, replaces the header's totalSfntSize (a lying header).
func bigWOFF(sfnt []byte, extra int, claim uint32) []byte {
	be := binary.BigEndian
	type tab struct {
		tag  uint32
		data []byte
	}
	var tabs []tab
	for i := 0; i < int(be.Uint16(sfnt[4:])); i++ {
		r := sfnt[12+16*i:]
		off, l := be.Uint32(r[8:]), be.Uint32(r[12:])
		tabs = append(tabs, tab{be.Uint32(r), sfnt[off : off+l]})
	}
	big := make([]byte, extra)
	x := uint32(12345)
	for i := 0; i < 32<<10; i++ { // incompressible prefix: a plausible deflate ratio
		x = x*1664525 + 1013904223
		big[i] = byte(x >> 24)
	}
	tabs = append(tabs, tab{0x7a7a7a7a, big})
	var body bytes.Buffer
	dir := make([]byte, 20*len(tabs))
	off := 44 + len(dir)
	total := 12 + 16*len(tabs)
	for i, tb := range tabs {
		var z bytes.Buffer
		zw, _ := zlib.NewWriterLevel(&z, zlib.BestCompression)
		zw.Write(tb.data)
		zw.Close()
		out := z.Bytes()
		if len(out) >= len(tb.data) {
			out = tb.data
		}
		var sum uint32
		for j := 0; j+4 <= len(tb.data); j += 4 {
			sum += be.Uint32(tb.data[j:])
		}
		e := dir[20*i:]
		be.PutUint32(e, tb.tag)
		be.PutUint32(e[4:], uint32(off))
		be.PutUint32(e[8:], uint32(len(out)))
		be.PutUint32(e[12:], uint32(len(tb.data)))
		be.PutUint32(e[16:], sum)
		body.Write(out)
		off += len(out)
		for off%4 != 0 {
			body.WriteByte(0)
			off++
		}
		total += (len(tb.data) + 3) &^ 3
	}
	if claim != 0 {
		total = int(claim)
	}
	h := make([]byte, 44)
	copy(h, "wOFF")
	copy(h[4:], sfnt[:4])
	be.PutUint32(h[8:], uint32(off))
	be.PutUint16(h[12:], uint16(len(tabs)))
	be.PutUint32(h[16:], uint32(total))
	be.PutUint16(h[20:], 1)
	return append(append(h, dir...), body.Bytes()...)
}

// A document using many small WOFF files that each inflate to tens of
// MiB: the decoded size is charged to the document's font budget before
// inflating (and decodes run a few at a time), so the fonts past the
// budget are never inflated. They used to be inflated and validated all
// at once, before the budget was looked at (8 URLs: +580 MiB; 14 URLs of
// 56 MiB: out of memory).
func TestWebFontDecodeChargedFirst(t *testing.T) {
	if testing.Short() {
		t.Skip("inflates up to 200 MiB of font data")
	}
	sfnt := fontFile(t, "wficons.ttf")
	for _, tc := range []struct {
		name  string
		claim uint32
	}{{"honest header", 0}, {"lying header", 64}} {
		t.Run(tc.name, func(t *testing.T) {
			const k, extra = 8, 24 << 20
			woff := bigWOFF(sfnt, extra, tc.claim)
			var sb strings.Builder
			sb.WriteString("<!doctype html><style>")
			fams := ""
			for i := 0; i < k; i++ {
				fmt.Fprintf(&sb, "@font-face{font-family:F%d;src:url(/big.woff?%d)}", i, i)
				fams += fmt.Sprintf("<p style='font-family:F%d'>&#xE88A;</p>", i)
			}
			sb.WriteString("body{font-size:20px}</style>" + fams)
			page := sb.String()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/big.woff") {
					w.Header().Set("Content-Type", "font/woff")
					w.Write(woff)
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Write([]byte(page))
			}))
			defer srv.Close()
			p := NewPage(Config{Width: 400, Height: 300, OnFrame: func(*image.RGBA, image.Rectangle) {}, OnConsole: func(string, string) {}})
			defer p.Close()
			peak := peakHeapDuring(func() {
				p.Navigate(srv.URL + "/p")
				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				p.WaitIdle(ctx)
			})
			var held, acct int64
			loaded := 0
			p.Do(context.Background(), func(d *Doc) {
				held = d.ds.wfonts.bytes
				acct = d.ds.mem.font.held()
				for _, ff := range d.ds.wfonts.fetches {
					if ff.raw != nil {
						loaded++
					}
				}
			})
			t.Logf("%d fonts of %d MiB decoded: %d kept (%d MiB, %d MiB charged), peak heap +%d MiB", k, extra>>20, loaded, held>>20, acct>>20, peak>>20)
			if loaded < 1 || held > maxDocFontBytes || acct != held {
				t.Errorf("kept %d fonts, %d bytes, charged %d (budget %d)", loaded, held, acct, maxDocFontBytes)
			}
			if peak > 300<<20 {
				t.Errorf("peak heap grew by %d MiB", peak>>20)
			}
		})
	}
}
