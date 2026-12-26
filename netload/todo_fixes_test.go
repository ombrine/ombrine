package netload

import (
	"context"
	"errors"
	"testing"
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
