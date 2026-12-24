package webapi

import (
	"reflect"
	"strings"
	"testing"
)

// feedAll feeds s in chunks of n bytes (n <= 0: whole).
func feedAll(p *sseParser, s string, n int) ([]sseEvent, error) {
	var out []sseEvent
	b := []byte(s)
	if n <= 0 {
		n = len(b) + 1
	}
	for len(b) > 0 {
		k := min(n, len(b))
		ev, err := p.Feed(b[:k])
		out = append(out, ev...)
		if err != nil {
			return out, err
		}
		b = b[k:]
	}
	return out, nil
}

func TestSSEParser(t *testing.T) {
	m := func(typ, data, id string) sseEvent { return sseEvent{Type: typ, Data: data, LastEventID: id} }
	cases := []struct {
		name  string
		in    string
		want  []sseEvent
		retry int64
		last  string
	}{
		{"basic", "data: hello\n\n", []sseEvent{m("message", "hello", "")}, -1, ""},
		{"multiline", "data: a\ndata: b\ndata\n\n", []sseEvent{m("message", "a\nb\n", "")}, -1, ""},
		{"no space strip twice", "data:  x\n\n", []sseEvent{m("message", " x", "")}, -1, ""},
		{"no colon space", "data:x\n\n", []sseEvent{m("message", "x", "")}, -1, ""},
		{"named", "event: ping\ndata: 1\n\ndata: 2\n\n", []sseEvent{m("ping", "1", ""), m("message", "2", "")}, -1, ""},
		{"event without data", "event: x\n\ndata: y\n\n", []sseEvent{m("message", "y", "")}, -1, ""},
		{"id", "id: 7\ndata: a\n\ndata: b\n\n", []sseEvent{m("message", "a", "7"), m("message", "b", "7")}, -1, "7"},
		{"id reset", "id: 7\ndata: a\n\nid\ndata: b\n\n", []sseEvent{m("message", "a", "7"), m("message", "b", "")}, -1, ""},
		{"id nul ignored", "id: 1\n\nid: a\x00b\ndata: z\n\n", []sseEvent{m("message", "z", "1")}, -1, "1"},
		{"id without dispatch", "id: 5\n", nil, -1, ""},
		{"id with empty data dispatch", "id: 5\n\n", nil, -1, "5"},
		{"comment", ": hi\ndata: c\n:\n\n", []sseEvent{m("message", "c", "")}, -1, ""},
		{"retry", "retry: 1500\n", nil, 1500, ""},
		{"retry bad", "retry: 15x\nretry: -1\nretry:\nretry: 1 \n", nil, -1, ""},
		{"retry huge", "retry: 99999999999999999999999\n", nil, sseMaxRetry, ""},
		{"crlf", "data: a\r\n\r\ndata: b\r\rdata: c\n\n", []sseEvent{m("message", "a", ""), m("message", "b", ""), m("message", "c", "")}, -1, ""},
		{"bom", "\xef\xbb\xbfdata: x\n\n", []sseEvent{m("message", "x", "")}, -1, ""},
		{"second bom kept", "\xef\xbb\xbf\xef\xbb\xbfdata: x\n\n", nil, -1, ""},
		{"utf8", "data: caf\xc3\xa9 \xe2\x82\n\n", []sseEvent{m("message", "café \ufffd", "")}, -1, ""},
		{"unknown field", "foo: bar\ndata: d\n\n", []sseEvent{m("message", "d", "")}, -1, ""},
		{"incomplete at end", "data: a\n\ndata: b\n", []sseEvent{m("message", "a", "")}, -1, ""},
		{"field case", "Data: x\n\n", nil, -1, ""},
		{"empty data line", "data\n\n", []sseEvent{m("message", "", "")}, -1, ""},
	}
	for _, c := range cases {
		for _, n := range []int{0, 1, 2, 3, 7} {
			p := newSSEParser()
			got, err := feedAll(p, c.in, n)
			if err != nil {
				t.Errorf("%s/%d: %v", c.name, n, err)
				continue
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s/%d: got %q, want %q", c.name, n, got, c.want)
			}
			if p.Retry != c.retry || p.LastID != c.last {
				t.Errorf("%s/%d: retry %d last %q, want %d %q", c.name, n, p.Retry, p.LastID, c.retry, c.last)
			}
		}
	}
}

// "data: b\r" then "\ndata..." in the next chunk is one line end; a CR
// alone followed by a new chunk is one too.
func TestSSEParserSplitCRLF(t *testing.T) {
	p := newSSEParser()
	ev1, _ := p.Feed([]byte("data: a\r"))
	ev2, _ := p.Feed([]byte("\n\r"))
	ev3, _ := p.Feed([]byte("\ndata: b\r"))
	ev4, _ := p.Feed([]byte("\r"))
	if len(ev1) != 0 || len(ev2) != 1 || ev2[0].Data != "a" || len(ev3) != 0 || len(ev4) != 1 || ev4[0].Data != "b" {
		t.Fatalf("got %q %q %q %q", ev1, ev2, ev3, ev4)
	}
}

func TestSSEParserReset(t *testing.T) {
	p := newSSEParser()
	feedAll(p, "id: 3\ndata: x\n\ndata: partial", 0)
	p.Reset()
	got, _ := feedAll(p, "\xef\xbb\xbfdata: y\n\n", 0)
	if len(got) != 1 || got[0].Data != "y" || got[0].LastEventID != "3" {
		t.Fatalf("after reset: %q", got)
	}
}

func TestSSEParserLimits(t *testing.T) {
	p := newSSEParser()
	p.limit = 100
	if _, err := feedAll(p, "data: "+strings.Repeat("x", 200), 7); err != errSSETooLong {
		t.Errorf("long line: err %v", err)
	}
	if _, err := p.Feed([]byte("data: x\n\n")); err != errSSETooLong {
		t.Errorf("after failure: err %v", err)
	}
	p = newSSEParser()
	p.limit = 100
	if _, err := feedAll(p, strings.Repeat("data: 0123456789\n", 20), 0); err != errSSETooLong {
		t.Errorf("long event: err %v", err)
	}
	// many short events in one chunk are fine
	p = newSSEParser()
	p.limit = 100
	got, err := feedAll(p, strings.Repeat("data: 0123456789\n\n", 50), 0)
	if err != nil || len(got) != 50 {
		t.Errorf("short events: %d, err %v", len(got), err)
	}
}

func FuzzSSEParser(f *testing.F) {
	f.Add([]byte("data: hello\n\n"), uint8(3))
	f.Add([]byte("\xef\xbb\xbfevent: x\r\ndata: a\r\nid: 1\r\nretry: 10\r\n\r\n"), uint8(1))
	f.Add([]byte(": c\rdata\r\r"), uint8(0))
	f.Add([]byte("id: a\x00\ndata:\xff\xfe\n\n"), uint8(2))
	f.Fuzz(func(t *testing.T, in []byte, split uint8) {
		p := newSSEParser()
		p.limit = 256
		n := int(split)
		if n == 0 {
			n = len(in) + 1
		}
		total := 0
		for b := in; len(b) > 0; {
			k := min(n, len(b))
			ev, err := p.Feed(b[:k])
			for _, e := range ev {
				total += len(e.Data)
				if e.Type == "" {
					t.Fatal("event without type")
				}
			}
			if err != nil {
				break
			}
			b = b[k:]
		}
		if total > 4*len(in)+16 {
			t.Fatalf("output %d bytes for %d input bytes", total, len(in))
		}
		if p.Retry < -1 || p.Retry > sseMaxRetry || len(p.line) > 256 || len(p.data) > 256 {
			t.Fatalf("state out of bounds: retry %d line %d data %d", p.Retry, len(p.line), len(p.data))
		}
		// whole and byte-by-byte parsing agree
		if len(in) < 512 {
			a, ea := feedAll(newSSEParser(), string(in), 0)
			b, eb := feedAll(newSSEParser(), string(in), 1)
			if (ea == nil) != (eb == nil) || !reflect.DeepEqual(a, b) {
				t.Fatalf("chunking changes the result: %q / %q", a, b)
			}
		}
	})
}
