package netload

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
)

// TestReferrerForPolicies checks every policy for same-origin,
// cross-origin and upgrade (http→https) requests. Downgrades
// (https→http) are covered by TestReferrerAndHeaders: they never carry a
// referrer (a deliberate deviation, see ReferrerFor).
func TestReferrerForPolicies(t *testing.T) {
	ref := reviewURL(t, "http://a.test/dir/page.html?q=1#frag")
	same := reviewURL(t, "http://a.test/other")
	cross := reviewURL(t, "http://b.test/x")
	up := reviewURL(t, "https://a.test/y") // same host, other scheme: cross-origin, not a downgrade
	const full, org = "http://a.test/dir/page.html?q=1", "http://a.test/"
	for _, c := range []struct {
		policy          string
		same, cross, up string
	}{
		{"", full, org, org},
		{PolicyNoReferrer, "", "", ""},
		{PolicyNoReferrerWhenDowngrade, full, full, full},
		{PolicySameOrigin, full, "", ""},
		{PolicyOrigin, org, org, org},
		{PolicyStrictOrigin, org, org, org},
		{PolicyOriginWhenCrossOrigin, full, org, org},
		{PolicyStrictOriginWhenCrossOrigin, full, org, org},
		{PolicyUnsafeURL, full, full, full},
		{"bogus", full, org, org},
	} {
		for _, k := range []struct {
			name string
			u    string
			want string
		}{{"same", same.String(), c.same}, {"cross", cross.String(), c.cross}, {"up", up.String(), c.up}} {
			if got := ReferrerFor(c.policy, ref, reviewURL(t, k.u)); got != k.want {
				t.Errorf("%q %s: %q, want %q", c.policy, k.name, got, k.want)
			}
		}
	}
	// credentials never leak
	withUser := reviewURL(t, "http://user:pw@a.test/p")
	if got := ReferrerFor(PolicyUnsafeURL, withUser, cross); got != "http://a.test/p" {
		t.Errorf("userinfo: %q", got)
	}
	// non-HTTP referrers never leak
	for _, s := range []string{"data:text/html,x", "about:blank", "file:///etc/passwd"} {
		if got := ReferrerFor(PolicyUnsafeURL, reviewURL(t, s), cross); got != "" {
			t.Errorf("%s: %q", s, got)
		}
	}
}

func TestRequestReferrer(t *testing.T) {
	ini := reviewURL(t, "http://a.test/p?q")
	tgt := reviewURL(t, "http://b.test/")
	if got := RequestReferrer(&Request{Initiator: ini}, tgt); got != "http://a.test/" {
		t.Errorf("default: %q", got)
	}
	if got := RequestReferrer(&Request{Initiator: ini, ReferrerPolicy: PolicyUnsafeURL}, tgt); got != "http://a.test/p?q" {
		t.Errorf("unsafe-url: %q", got)
	}
	if got := RequestReferrer(&Request{Initiator: ini, NoReferrer: true, ReferrerPolicy: PolicyUnsafeURL}, tgt); got != "" {
		t.Errorf("NoReferrer: %q", got)
	}
	if got := RequestReferrer(&Request{Initiator: ini, Referrer: reviewURL(t, "http://a.test/r"), ReferrerPolicy: PolicyUnsafeURL}, tgt); got != "http://a.test/r" {
		t.Errorf("Referrer: %q", got)
	}
	if got := RequestReferrer(nil, tgt); got != "" {
		t.Errorf("nil: %q", got)
	}
}

// Each redirect hop applies the (possibly updated) policy to the value
// the previous hop sent, as Fetch's main fetch and Chromium do: after a
// cross-origin hop reduced the referrer to the origin, coming back to
// the referrer's origin does not restore the full URL. Response.Referrer
// is the value of the final hop.
func TestReferrerRedirectHops(t *testing.T) {
	var mu sync.Mutex
	var got []string
	l := reviewLoader(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Host+r.URL.Path+" "+r.Header.Get("Referer"))
		mu.Unlock()
		switch r.URL.Path {
		case "/a1":
			http.Redirect(w, r, "http://b.test/b1", http.StatusFound)
		case "/b1":
			http.Redirect(w, r, "http://a.test/a2", http.StatusFound)
		case "/p1":
			w.Header().Set("Referrer-Policy", "unknown-token, origin")
			http.Redirect(w, r, "http://a.test/p2", http.StatusFound)
		}
	}))
	ini := reviewURL(t, "http://a.test/private?q=1")
	resp, err := l.Fetch(context.Background(), Request{URL: reviewURL(t, "http://a.test/a1"), Dest: DestDocument, Initiator: ini})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a.test/a1 http://a.test/private?q=1", "b.test/b1 http://a.test/", "a.test/a2 http://a.test/"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("hops: %q want %q", got, want)
	}
	if resp.Referrer != "http://a.test/" {
		t.Errorf("Response.Referrer = %q", resp.Referrer)
	}

	got = nil
	resp, err = l.Fetch(context.Background(), Request{URL: reviewURL(t, "http://a.test/p1"), Dest: DestDocument,
		Initiator: ini, ReferrerPolicy: PolicyUnsafeURL})
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"a.test/p1 http://a.test/private?q=1", "a.test/p2 http://a.test/"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("policy hop: %q want %q", got, want)
	}
	if resp.Referrer != "http://a.test/" {
		t.Errorf("Response.Referrer = %q", resp.Referrer)
	}

	got = nil
	resp, err = l.Fetch(context.Background(), Request{URL: reviewURL(t, "http://a.test/plain"), Dest: DestEmpty,
		Initiator: ini, NoReferrer: true})
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != "[a.test/plain ]" || resp.Referrer != "" {
		t.Errorf("NoReferrer: %q %q", got, resp.Referrer)
	}

	d, err := l.Fetch(context.Background(), Request{URL: reviewURL(t, "data:text/html,x"), Dest: DestIframe, Initiator: ini})
	if err != nil {
		t.Fatal(err)
	}
	if d.Referrer != "http://a.test/" {
		t.Errorf("data: Referrer = %q", d.Referrer)
	}
}
