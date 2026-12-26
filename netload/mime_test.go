package netload

import (
	"bytes"
	"testing"
)

func TestParseMIMEType(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"text/html", "text/html", true},
		{" TEXT/HTML ; Charset=UTF-8", "text/html;charset=UTF-8", true},
		{`text/html;charset="shift_jis"iso-2022-jp`, "text/html;charset=shift_jis", true},
		{`text/html;charset="a\"b"`, `text/html;charset="a\"b"`, true},
		{"text/html;charset=", "text/html", true},
		{"text/html;;;charset=gbk", "text/html;charset=gbk", true},
		{"text/html;charset=gbk;charset=windows-1255", "text/html;charset=gbk", true},
		{"text/html;charset=gbk(", "text/html;charset=\"gbk(\"", true},
		{"text/html;x=(;charset=gbk", "text/html;x=\"(\";charset=gbk", true},
		{"text/html;test=\"\";charset=gbk", "text/html;test=\"\";charset=gbk", true},
		{"text/html;charset=\"", "text/html;charset=\"\"", true},
		{"text/html;charset= gbk ", `text/html;charset=" gbk"`, true},
		{"text", "", false},
		{"/html", "", false},
		{"text/", "", false},
		{"te xt/html", "", false},
		{"text/ht ml", "", false},
		{"", "", false},
	} {
		m, ok := ParseMIMEType(tc.in)
		if ok != tc.ok || (ok && m.String() != tc.want) {
			t.Errorf("ParseMIMEType(%q) = %q,%v want %q,%v", tc.in, m.String(), ok, tc.want, tc.ok)
		}
	}
}

func TestExtractMIMEType(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		want string
	}{
		{[]string{"text/plain;charset=gbk, text/html"}, "text/html"},
		{[]string{"text/html;charset=gbk", "text/html"}, "text/html;charset=gbk"},
		{[]string{"text/html;charset=gbk, */*"}, "text/html;charset=gbk"},
		{[]string{`text/html;x=",text/plain"`}, `text/html;x=",text/plain"`},
		{[]string{"text/html, bogus"}, "text/html"},
	} {
		m, ok := ExtractMIMEType(tc.in)
		if !ok || m.String() != tc.want {
			t.Errorf("ExtractMIMEType(%q) = %q,%v want %q", tc.in, m.String(), ok, tc.want)
		}
	}
	if _, ok := ExtractMIMEType([]string{"bogus"}); ok {
		t.Error("bogus accepted")
	}
}

func TestSniffMIME(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	for _, tc := range []struct {
		name, header string
		noSniff      bool
		data         []byte
		want         string
	}{
		{"html no type", "", false, []byte("  <!DOCTYPE html><p>"), "text/html"},
		{"html lower", "", false, []byte("\n<html>"), "text/html"},
		{"html comment", "", false, []byte("<!-- x -->"), "text/html"},
		{"html needs terminator", "", false, []byte("<htmlx>"), "text/plain"},
		{"html nosniff unknown", "", true, []byte("<html>"), "text/plain"},
		{"xml", "", false, []byte("  <?xml version='1.0'?>"), "text/xml"},
		{"pdf", "", false, []byte("%PDF-1.4"), "application/pdf"},
		{"png", "", false, png, "image/png"},
		{"gif", "", false, []byte("GIF89a...."), "image/gif"},
		{"jpeg", "", false, []byte("\xff\xd8\xff\xe0"), "image/jpeg"},
		{"webp", "", false, []byte("RIFF\x10\x00\x00\x00WEBPVP8 "), "image/webp"},
		{"bmp", "", false, []byte("BM......"), "image/bmp"},
		{"ico", "", false, []byte("\x00\x00\x01\x00\x01\x00"), "image/x-icon"},
		{"gzip", "", false, []byte("\x1f\x8b\x08\x00"), "application/x-gzip"},
		{"zip", "", false, []byte("PK\x03\x04"), "application/zip"},
		{"ogg", "", false, []byte("OggS\x00\x02"), "application/ogg"},
		{"mp4", "", false, []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"), "video/mp4"},
		{"webm", "", false, []byte("\x1a\x45\xdf\xa3\x9f\x42\x86\x81\x01\x42\x82\x84webm"), "video/webm"},
		{"text", "", false, []byte("hello world"), "text/plain"},
		{"binary", "", false, []byte("hel\x00lo"), "application/octet-stream"},
		{"bom text", "", false, []byte("\xef\xbb\xbf\x00\x01"), "text/plain"},
		{"unknown/unknown", "unknown/unknown", false, []byte("<html>"), "text/html"},
		{"*/*", "*/*", false, png, "image/png"},
		{"apache bug text", "text/plain", false, []byte("hello"), "text/plain"},
		{"apache bug binary", "text/plain; charset=UTF-8", false, png, "image/png"},
		{"apache bug binary no html", "text/plain", false, []byte("<html>\x00"), "application/octet-stream"},
		{"apache bug nosniff", "text/plain", true, png, "text/plain"},
		{"explicit html", "text/html; charset=utf-8", false, png, "text/html;charset=utf-8"},
		{"explicit css", "text/css", false, []byte("<html>"), "text/css"},
		{"image mislabeled", "image/gif", false, png, "image/png"},
		{"image unknown sig", "image/svg+xml", false, []byte("<svg>"), "image/svg+xml"},
		{"image nosniff", "image/gif", true, png, "image/gif"},
		{"bad header", "nonsense", false, []byte("<html>"), "text/html"},
	} {
		if got := SniffMIME(tc.header, tc.noSniff, tc.data); got != tc.want {
			t.Errorf("%s: SniffMIME = %q want %q", tc.name, got, tc.want)
		}
	}
	// Only the first 1445 bytes are examined.
	big := append(bytes.Repeat([]byte("a"), 2000), 0)
	if got := SniffMIME("", false, big); got != "text/plain" {
		t.Errorf("bounded scan: %q", got)
	}
	if SniffFont([]byte("wOF2....")) != "font/woff2" || SniffImage(png) != "image/png" {
		t.Error("SniffFont/SniffImage")
	}
}

// WHATWG MIME Sniffing §6.2.1: MP3 without ID3 tag (two consecutive
// valid MPEG Layer III frame headers at the computed frame boundary).
func TestSniffMP3WithoutID3(t *testing.T) {
	makeFrames := func(hdr [4]byte, frameLen int, second [4]byte) []byte {
		b := make([]byte, frameLen+4)
		copy(b[0:4], hdr[:])
		copy(b[frameLen:frameLen+4], second[:])
		return b
	}
	// MPEG-1 (version=3 -> 0xFB), Layer III (layer=1), 128 kbps (idx=9),
	// 44100 Hz (idx=0), pad=0 -> floor(128000*144/44100)+0 = 417 bytes.
	hdr128 := [4]byte{0xff, 0xfb, 0x90, 0x00}
	mp3 := makeFrames(hdr128, 417, hdr128)

	// Same with padding=1 -> 418 bytes.
	hdrPad := [4]byte{0xff, 0xfb, 0x92, 0x00}
	mp3Pad := makeFrames(hdrPad, 418, hdr128)

	// MPEG-2 (version=2 -> 0xF3), Layer III (layer=1), 64 kbps (idx=8 -> mp25Rates[8]=64000),
	// 44100 Hz (idx=0), pad=0 -> floor(64000*144/44100) = 208 bytes.
	hdrV2 := [4]byte{0xff, 0xf3, 0x80, 0x00}
	mp3V2 := makeFrames(hdrV2, 208, hdrV2)

	for _, tc := range []struct {
		name, header string
		noSniff      bool
		data         []byte
		want         string
	}{
		{"mp3 no type", "", false, mp3, "audio/mpeg"},
		{"mp3 padded", "", false, mp3Pad, "audio/mpeg"},
		{"mp3 mpeg2", "", false, mp3V2, "audio/mpeg"},
		{"mp3 audio context", "audio/ogg", false, mp3, "audio/mpeg"},
		{"mp3 apache text/plain", "text/plain", false, mp3, "audio/mpeg"},
		{"mp3 nosniff audio", "audio/ogg", true, mp3, "audio/ogg"},
		{"mp3 octet-stream kept", "application/octet-stream", false, mp3, "application/octet-stream"},
		{"truncated single frame", "", false, mp3[:417], "application/octet-stream"},
		{"bad second sync", "", false, makeFrames(hdr128, 417, [4]byte{0x00, 0x00, 0x00, 0x00}), "application/octet-stream"},
		{"layer II rejected", "", false, makeFrames([4]byte{0xff, 0xfd, 0x90, 0x00}, 417, [4]byte{0xff, 0xfd, 0x90, 0x00}), "application/octet-stream"},
		{"reserved bitrate", "", false, makeFrames([4]byte{0xff, 0xfb, 0xf0, 0x00}, 417, hdr128), "application/octet-stream"},
		{"reserved samplerate", "", false, makeFrames([4]byte{0xff, 0xfb, 0x9c, 0x00}, 417, hdr128), "application/octet-stream"},
		{"zero bitrate", "", false, makeFrames([4]byte{0xff, 0xfb, 0x00, 0x00}, 4, hdr128), "application/octet-stream"},
		{"short 3 bytes", "", false, []byte{0xff, 0xfb, 0x90}, "text/plain"},
	} {
		if got := SniffMIME(tc.header, tc.noSniff, tc.data); got != tc.want {
			t.Errorf("%s: SniffMIME = %q, want %q", tc.name, got, tc.want)
		}
	}
}
