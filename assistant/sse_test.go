package assistant

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func readAllEvents(body string, lim Limits) ([]sseEvent, error) {
	r := newSSEReader(io.NopCloser(strings.NewReader(body)), lim)
	defer r.close()
	var out []sseEvent
	for {
		ev, err := r.next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, sseEvent{Name: ev.Name, Data: append([]byte(nil), ev.Data...)})
	}
}

func TestSSEBasics(t *testing.T) {
	cases := []struct {
		name, in string
		want     []string // name|data
	}{
		{"lf", "data: a\n\ndata: b\n\n", []string{"|a", "|b"}},
		{"crlf", "data: a\r\n\r\nevent: x\r\ndata: b\r\n\r\n", []string{"|a", "x|b"}},
		{"bare cr", "data: a\r\rdata: b\r\r", []string{"|a", "|b"}},
		{"multiline", "data: a\ndata: b\n\n", []string{"|a\nb"}},
		{"comments", ": OPENROUTER PROCESSING\n\n: keepalive\ndata: x\n\n", []string{"|x"}},
		{"no space", "data:x\n\n", []string{"|x"}},
		{"eof without blank", "data: last", []string{"|last"}},
		{"ignored fields", "id: 3\nretry: 10\nfoo: bar\ndata: y\n\n", []string{"|y"}},
		{"empty data line", "data:\ndata: z\n\n", []string{"|\nz"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			evs, err := readAllEvents(c.in, DefaultLimits)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range evs {
				got = append(got, e.Name+"|"+string(e.Data))
			}
			if strings.Join(got, ",") != strings.Join(c.want, ",") {
				t.Errorf("got %q want %q", got, c.want)
			}
		})
	}
}

func TestSSELimits(t *testing.T) {
	long := "data: " + strings.Repeat("x", 5000) + "\n\n"
	if _, err := readAllEvents(long, smallLimits(func(l *Limits) { l.MaxLine = 1000 })); !errors.Is(err, ErrTooLarge) {
		t.Errorf("long line: %v", err)
	}
	many := strings.Repeat("data: "+strings.Repeat("y", 500)+"\n", 10) + "\n"
	if _, err := readAllEvents(many, smallLimits(func(l *Limits) { l.MaxEvent = 2000 })); !errors.Is(err, ErrTooLarge) {
		t.Errorf("big event: %v", err)
	}
	stream := strings.Repeat("data: abc\n\n", 1000)
	if _, err := readAllEvents(stream, smallLimits(func(l *Limits) { l.MaxStream = 2000 })); !errors.Is(err, ErrTooLarge) {
		t.Errorf("big stream: %v", err)
	}
	if _, err := readAllEvents(stream, smallLimits(func(l *Limits) { l.MaxEvents = 10 })); !errors.Is(err, ErrTooLarge) {
		t.Errorf("many events: %v", err)
	}
	crs := "data: " + strings.Repeat("\r", 10000)
	if _, err := readAllEvents(crs, DefaultLimits); !errors.Is(err, ErrTooLarge) {
		t.Errorf("many CRs: %v", err)
	}
}

// blockingBody returns one chunk then blocks until closed.
type blockingBody struct {
	first  []byte
	closed chan struct{}
}

func (b *blockingBody) Read(p []byte) (int, error) {
	if len(b.first) > 0 {
		n := copy(p, b.first)
		b.first = b.first[n:]
		return n, nil
	}
	<-b.closed
	return 0, errors.New("closed")
}

func (b *blockingBody) Close() error {
	select {
	case <-b.closed:
	default:
		close(b.closed)
	}
	return nil
}

func TestSSEStall(t *testing.T) {
	body := &blockingBody{first: []byte("data: a\n\n"), closed: make(chan struct{})}
	r := newSSEReader(body, smallLimits(func(l *Limits) { l.Idle = 100 * time.Millisecond }))
	defer r.close()
	if ev, err := r.next(); err != nil || string(ev.Data) != "a" {
		t.Fatalf("first event: %q %v", ev.Data, err)
	}
	start := time.Now()
	_, err := r.next()
	if !errors.Is(err, ErrStalled) {
		t.Errorf("want ErrStalled, got %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("stall took %v", time.Since(start))
	}
}
