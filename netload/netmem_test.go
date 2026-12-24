package netload

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// The transports advertise a maximum frame size of 64 KiB, which bounds
// the read buffer every HTTP/2 connection keeps while it lives;
// net/http's own default is 1 MiB per connection.
func TestHTTP2MaxReadFrameSize(t *testing.T) {
	l := newNetTestServer(t, false).loader(t, nil)
	if p := l.pool("https://a.test", classPage, false); p.tr.HTTP2 == nil || p.tr.HTTP2.MaxReadFrameSize != http2MaxReadFrame || http2MaxReadFrame > 64<<10 {
		t.Fatalf("pool transport HTTP2 config: %+v", p.tr.HTTP2)
	}
	// on the wire: the client's SETTINGS frame
	cert, pool := testCert(t, "h2.test")
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"h2"}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan map[uint16]uint32, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			got <- nil
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(10 * time.Second))
		const preface = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"
		pre := make([]byte, len(preface))
		var hd [9]byte
		if _, err := io.ReadFull(c, pre); err != nil || string(pre) != preface {
			got <- nil
			return
		}
		if _, err := io.ReadFull(c, hd[:]); err != nil || hd[3] != 4 { // SETTINGS
			got <- nil
			return
		}
		n := int(hd[0])<<16 | int(hd[1])<<8 | int(hd[2])
		p := make([]byte, min(n, 600))
		if _, err := io.ReadFull(c, p); err != nil || n%6 != 0 || n > 600 {
			got <- nil
			return
		}
		m := map[uint16]uint32{}
		for i := 0; i+6 <= n; i += 6 {
			m[binary.BigEndian.Uint16(p[i:])] = binary.BigEndian.Uint32(p[i+2:])
		}
		got <- m
	}()
	tr := NewTransport()
	tr.Proxy = nil
	tr.TLSClientConfig.RootCAs = pool
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, ln.Addr().String())
	}
	defer tr.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://h2.test/", nil)
	go func() {
		if resp, err := tr.RoundTrip(req); err == nil {
			resp.Body.Close()
		}
	}()
	select {
	case m := <-got:
		const settingMaxFrameSize = 5
		if v := m[settingMaxFrameSize]; m == nil || v != http2MaxReadFrame {
			t.Errorf("client SETTINGS %v: SETTINGS_MAX_FRAME_SIZE must be %d", m, http2MaxReadFrame)
		}
	case <-ctx.Done():
		t.Fatal("no SETTINGS frame from the client")
	}
}

// A body of exactly its declared length is read into a buffer of about
// that size: it used to end up in one of twice the size about half of
// the time (bytes.Buffer wants MinRead bytes of room for the read that
// finds the end), and encoded images are kept by their documents.
func TestReadLimitedSizedBuffer(t *testing.T) {
	var total, capTotal int
	for n := 1000; n < 200<<10; n += 997 {
		b, err := readLimited(bytes.NewReader(make([]byte, n)), 1<<30, int64(n))
		if err != nil || len(b) != n {
			t.Fatalf("readLimited(%d) = %d bytes, %v", n, len(b), err)
		}
		// the allocator rounds up to a size class (at most 1/8 more, or
		// a page for large buffers)
		if max := n + bytes.MinRead + n/8 + 8192; cap(b) > max {
			t.Errorf("a %d byte body with a declared length sits in a %d byte buffer", n, cap(b))
		}
		total += n
		capTotal += cap(b)
	}
	if capTotal > total+total/8 {
		t.Errorf("bodies of %d bytes in all hold %d bytes of buffers", total, capTotal)
	}
	// a declared length is still only a hint: no large reservation for
	// a header alone, and wrong lengths read correctly
	if b, err := readLimited(bytes.NewReader([]byte("short")), 1<<30, 1<<29); err != nil || string(b) != "short" || cap(b) > maxPrealloc+2*bytes.MinRead+8192 {
		t.Errorf("short body with a huge declared length: %q, cap %d, %v", b, cap(b), err)
	}
	if b, err := readLimited(bytes.NewReader(make([]byte, 5000)), 1<<30, 10); err != nil || len(b) != 5000 {
		t.Errorf("long body with a small declared length: %d bytes, %v", len(b), err)
	}
	if _, err := readLimited(bytes.NewReader(make([]byte, 5000)), 4999, 5000); err != ErrTooLarge {
		t.Errorf("body over the limit: %v", err)
	}
}
