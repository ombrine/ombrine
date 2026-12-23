package netload

import "context"

// Observer watches a Loader's fetches for developer tooling (the MCP
// server's network inspection, package agent). It sees every Fetch (and
// FetchStream) of the loader, whatever the scheme, after the request is
// built by the caller and before netload adds its own headers (cookies,
// User-Agent, client hints): Request.Header holds the caller's headers.
type Observer interface {
	// ObserveFetch is called on the fetching goroutine when Fetch starts.
	// The returned function, if not nil, is called exactly once when Fetch
	// returns, with its outcome; a streamed body (FetchStream) continues
	// after that, so resp.Body is then only the first bytes. req must not
	// be retained or modified after ObserveFetch returns (copy what is
	// needed); resp is the caller's and must not be modified. Both calls
	// must be fast and must not call back into the Loader.
	//
	// A non-nil fail makes Fetch return fail without touching the network
	// (offline emulation); done, if not nil, is still called with it.
	ObserveFetch(ctx context.Context, req *Request) (done func(resp *Response, err error), fail error)
}

// observedFetch is Fetch with the Observer's calls around it. A panic in
// the observer is the observer's bug, but it must not take the fetch
// down with it.
func (l *Loader) observedFetch(ctx context.Context, req Request) (*Response, error) {
	done, fail := l.observeStart(ctx, &req)
	var resp *Response
	err := fail
	if fail == nil {
		resp, err = l.fetch(ctx, req)
	}
	if done != nil {
		func() {
			defer func() { _ = recover() }()
			done(resp, err)
		}()
	}
	return resp, err
}

func (l *Loader) observeStart(ctx context.Context, req *Request) (done func(*Response, error), fail error) {
	defer func() {
		if recover() != nil {
			done, fail = nil, nil
		}
	}()
	r := *req // the observer gets a copy: it cannot change the request
	return l.Observer.ObserveFetch(ctx, &r)
}
