package netload

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"
	"weak"
)

// Fix 1 (25d): contentblock $redirect local stubs must not be served for
// requests that fail Mixed Content blocking or Fetch bad-port checks.
func TestBlockerLocalStubRespectsMixedContentAndBadPort(t *testing.T) {
	l := &Loader{Blocker: stubDecider{}}
	httpsPage := mustURL(t, "https://page.example/index.html")

	// Blockable mixed content (http script on https page): must fail with
	// ErrMixedContent, not return a 200 local stub.
	_, err := l.Fetch(context.Background(), Request{
		URL:       mustURL(t, "http://ads.example/ad.js"),
		Dest:      DestScript,
		Initiator: httpsPage,
		TopLevel:  httpsPage,
	})
	if !errors.Is(err, ErrMixedContent) {
		t.Errorf("http script on https page with $redirect stub: got err=%v, want ErrMixedContent", err)
	}

	// Fetch bad port (port 25): must fail with ErrBadPort, not return a 200 stub.
	_, err = l.Fetch(context.Background(), Request{
		URL:       mustURL(t, "https://ads.example:25/ad.js"),
		Dest:      DestScript,
		Initiator: httpsPage,
		TopLevel:  httpsPage,
	})
	if !errors.Is(err, ErrBadPort) {
		t.Errorf("port 25 with $redirect stub: got err=%v, want ErrBadPort", err)
	}

	// Upgradeable mixed content (http image) on bad port 25: still ErrBadPort.
	_, err = l.Fetch(context.Background(), Request{
		URL:       mustURL(t, "http://ads.example:25/pixel.png"),
		Dest:      DestImage,
		Initiator: httpsPage,
		TopLevel:  httpsPage,
	})
	if !errors.Is(err, ErrBadPort) {
		t.Errorf("http image on port 25 with $redirect stub: got err=%v, want ErrBadPort", err)
	}

	// Normal https request on a valid port still gets the local stub with CORS.
	resp, err := l.Fetch(context.Background(), Request{
		URL:       mustURL(t, "https://ads.example/ad.js"),
		Dest:      DestScript,
		Initiator: httpsPage,
		TopLevel:  httpsPage,
	})
	if err != nil || resp.Status != 200 || string(resp.Body) != "x" ||
		resp.Header.Get("Access-Control-Allow-Origin") != "https://page.example" {
		t.Errorf("valid https stub: err=%v resp=%+v", err, resp)
	}
}

// Fix 2 (32): a completed Fetch on the default path must not pin its
// request context in the runtime's timer heap until Loader.Timeout.
func TestFetchStoppedTimerReleasesContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	}))
	defer srv.Close()

	l := NewLoader()
	l.Timeout = 10 * time.Minute // far longer than the GC wait below
	l.AllowPrivateNetwork = true
	defer l.CloseIdleConnections()

	doc := mustURL(t, srv.URL+"/doc")
	makeWeak := func() weak.Pointer[ctxPayload] {
		v := &ctxPayload{buf: make([]byte, 1<<20)}
		ctx := context.WithValue(context.Background(), ctxPayloadKey{}, v)
		resp, err := l.Fetch(ctx, Request{
			URL:                   mustURL(t, srv.URL+"/sub"),
			Dest:                  DestEmpty,
			Initiator:             doc,
			TopLevel:              doc,
			InitiatorAddressSpace: AddressLoopback,
		})
		if err != nil || string(resp.Body) != "ok" {
			t.Fatalf("Fetch: %v %+v", err, resp)
		}
		return weak.Make(v)
	}

	const n = 8
	vals := make([]weak.Pointer[ctxPayload], n)
	for i := range n {
		vals[i] = makeWeak()
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		alive := 0
		for _, w := range vals {
			if w.Value() != nil {
				alive++
			}
		}
		if alive == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d request context values still pinned with 10m Loader.Timeout", alive, n)
		}
		runtime.GC()
		time.Sleep(15 * time.Millisecond)
	}

	// Default path timeout must still report context.DeadlineExceeded
	// (including for custom scheme handlers that inspect ctx.Err()).
	l2 := NewLoader()
	l2.Timeout = 80 * time.Millisecond
	l2.RegisterScheme("slowtest", func(ctx context.Context, req *Request) (*Response, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	_, err := l2.Fetch(context.Background(), Request{URL: mustURL(t, "slowtest://hang")})
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		t.Errorf("scheme handler timeout err = %v, want context.DeadlineExceeded (not Canceled)", err)
	}
}

// Fix 2 (32): verify newFetchTimer clears its cancel pointer on stop/cancel
// and reports context.DeadlineExceeded on expiry.
func TestFetchTimerClearsCancelAndReportsDeadline(t *testing.T) {
	ctx, cancel, ft := newFetchTimer(context.Background(), time.Hour)
	if ft.cancel.Load() == nil {
		t.Fatal("cancel pointer nil while running")
	}
	cancel()
	if ft.cancel.Load() != nil {
		t.Fatal("cancel pointer not cleared after cancel()")
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Errorf("manual cancel Err = %v, want context.Canceled", ctx.Err())
	}

	ctx2, cancel2, ft2 := newFetchTimer(context.Background(), 30*time.Millisecond)
	defer cancel2()
	<-ctx2.Done()
	if !ft2.fired() {
		t.Fatal("fetchTimer not marked fired")
	}
	if !errors.Is(ctx2.Err(), context.DeadlineExceeded) || errors.Is(ctx2.Err(), context.Canceled) {
		t.Errorf("expired fetchTimer ctx.Err() = %v, want context.DeadlineExceeded", ctx2.Err())
	}
	if !errors.Is(context.Cause(ctx2), context.DeadlineExceeded) {
		t.Errorf("expired fetchTimer Cause = %v, want context.DeadlineExceeded", context.Cause(ctx2))
	}
}

// Fix 3 (19a): DestMedia streams use an idle timeout (reset on bytes
// received) rather than a whole-fetch timeout.
func TestMediaStreamIdleTimeout(t *testing.T) {
	// Active stream: sends chunks every 50ms for 400ms (well past 150ms Timeout).
	chunk := bytes.Repeat([]byte("m"), 2048)
	active := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.WriteHeader(200)
		for i := 0; i < 8; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-time.After(50 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
		}
	}))
	defer active.Close()

	l := NewLoader()
	l.Timeout = 150 * time.Millisecond
	resp, st, err := l.FetchStream(context.Background(), Request{
		URL:  mustURL(t, active.URL+"/clip.mp4"),
		Dest: DestMedia,
	})
	if err != nil || st == nil {
		t.Fatalf("FetchStream active media: %v (stream %v)", err, st != nil)
	}
	got, err := readAllStream(resp, st)
	if err != nil || len(got) != 8*len(chunk) {
		t.Fatalf("active media stream: got %d bytes (want %d), err=%v", len(got), 8*len(chunk), err)
	}

	// Stalled media stream: sends initial chunk then stalls past Timeout -> ErrTimeout.
	release := make(chan struct{})
	defer close(release)
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.WriteHeader(200)
		w.Write(chunk)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer stalled.Close()

	resp, st, err = l.FetchStream(context.Background(), Request{
		URL:  mustURL(t, stalled.URL+"/stall.mp4"),
		Dest: DestMedia,
	})
	if err != nil || st == nil {
		t.Fatalf("FetchStream stalled media: %v (stream %v)", err, st != nil)
	}
	_, err = readAllStream(resp, st)
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		t.Fatalf("stalled media stream: err=%v, want ErrTimeout / DeadlineExceeded", err)
	}
}
