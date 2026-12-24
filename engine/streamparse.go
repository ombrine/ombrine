package engine

import (
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	htmlp "browser/html"
	"browser/netload"
)

// Streaming document loads.
//
// A top-level HTML document is parsed as it arrives (netload.FetchStream),
// as browsers do: the document commits when the response headers and the
// first bytes are in, the preload scanner runs over every new piece of
// text (so the style sheets and scripts of the <head> are requested
// while the server still sends the body), the parser consumes what has
// arrived in parseStep tasks, and rendering may paint the partial
// document (render.go) once the render-blocking style sheets are in.
//
// A reader goroutine owns the netload.Stream: it decodes the bytes
// (netload.TextDecoder, the encoding sniffed from the first bytes) and
// hands the text to the event loop through docStream.pending, posting
// at most one task at a time. The document's context ending (navigation
// away, Stop, close) cancels the fetch.

// docStream is the state of a document whose HTML is still arriving.
type docStream struct {
	done    bool // the body ended (everything is in parseSrc)
	queued  bool // a parseStep task is posted
	scan    preloadScanner
	scanPos int // offset in parseSrc where the preload scan resumes

	mu       sync.Mutex // guards the fields below (reader goroutine)
	pending  strings.Builder
	final    bool
	err      error
	notified bool // a streamData task is posted
}

// loadStream starts parsing an HTML response whose body continues in st.
// cancel aborts the network fetch.
func (ds *docState) loadStream(resp *netload.Response, st *netload.Stream, cancel func()) {
	enc, _ := netload.SniffHTMLEncodingParent(resp.Body, resp.Header.Get("Content-Type"), ds.parentEncoding())
	ds.doc.CharacterSet = enc
	dec := netload.NewTextDecoder(enc)
	ds.parser = htmlp.NewParser(htmlp.ParseOptions{
		URL:              ds.url.String(),
		ScriptingEnabled: ds.scripting,
		OnScript:         ds.onScript,
		Document:         ds.doc,
	})
	ds.parsing = true
	ds.parseSrc = dec.Decode(resp.Body, false)
	ds.setParser()
	s := &docStream{}
	ds.stream = s
	s.scanPos = ds.scanPreloads(&s.scan, ds.parseSrc, 0, false)
	s.releaseScanText(false)
	ds.queueParse()

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer st.Close()
		defer func() { recover() }() // a decoder panic ends the stream (the document stays partial)
		for {
			b, err := st.Next()
			final := err != nil
			text := dec.Decode(b, final)
			s.mu.Lock()
			s.pending.WriteString(text)
			if final {
				s.final, s.err = true, err
			}
			post := !s.notified && (s.pending.Len() > 0 || final)
			s.notified = s.notified || post
			s.mu.Unlock()
			if post {
				for !ds.post("networking", ds.streamData) {
					// a full task queue: retry, the loop drains it
					select {
					case <-ds.ctx.Done():
						return
					case <-time.After(10 * time.Millisecond):
					}
				}
			}
			if final {
				return
			}
		}
	}()
	go func() {
		select {
		case <-ds.ctx.Done():
		case <-done:
		}
		cancel()
	}()
}

// streamData moves the text the reader goroutine received into parseSrc,
// continues the preload scan and schedules parsing (loop task).
func (ds *docState) streamData() {
	s := ds.stream
	if s == nil {
		return
	}
	s.mu.Lock()
	s.notified = false
	s.mu.Unlock()
	if ds.streamTake() {
		ds.queueParse()
	}
}

// streamTake moves the text received so far into parseSrc and continues
// the preload scan. It reports whether there was anything new (text or
// the end of the body).
func (ds *docState) streamTake() bool {
	s := ds.stream
	if s == nil || s.done || ds.unloaded || ds.aborted {
		return false
	}
	s.mu.Lock()
	text := s.pending.String()
	s.pending.Reset()
	final, err := s.final, s.err
	s.mu.Unlock()
	if text == "" && !final {
		return false
	}
	if text != "" {
		// drop the text both the parser and the scanner are done with
		if cut := min(ds.parsePos, s.scanPos); cut > 0 {
			ds.parseSrc = ds.parseSrc[cut:]
			ds.parsePos -= cut
			s.scanPos -= cut
		}
		ds.parseSrc += text
	}
	if final {
		s.done = true
		if ds.perf != nil {
			ds.perf.Fetch.ResponseEnd = time.Now() // the body's end, not the headers'
		}
		if err != nil && err != io.EOF && !errors.Is(err, io.ErrClosedPipe) && ds.ctx.Err() == nil {
			ds.p.console("warn", "loading "+redactURL(ds.url)+" stopped: "+err.Error())
		}
	}
	s.scanPos = ds.scanPreloads(&s.scan, ds.parseSrc, s.scanPos, final)
	s.releaseScanText(final)
	return true
}

// releaseScanText drops the preload scanner's references into the text
// it scanned. Its reused attribute storage holds substrings of that
// text: between two pieces they kept superseded copies of parseSrc
// alive (each streamTake makes a new string), and after the last one
// the whole source of the document, for as long as the document lived
// (0.8 MB per document on average, 2.3 MB for an amazon.fr search
// page). When the scan is over the rest of the state goes too: the
// <picture> sources and namespace names are substrings as well.
func (s *docStream) releaseScanText(over bool) {
	if over {
		s.scan = preloadScanner{done: true}
		return
	}
	clear(s.scan.attrBuf[:cap(s.scan.attrBuf)])
}

// queueParse posts a parseStep task unless one is pending.
func (ds *docState) queueParse() {
	if s := ds.stream; s != nil {
		if s.queued {
			return
		}
		s.queued = true
	}
	ds.post("networking", ds.parseStep)
}

// streamWaiting reports whether parsing waits for more of the document.
func (ds *docState) streamWaiting() bool {
	return ds.stream != nil && !ds.stream.done
}

// parserStarved reports whether the parser has consumed everything that
// arrived and waits for the network: the loop is idle, so a first
// paint of the partial document costs no parsing time (render.go).
func (ds *docState) parserStarved() bool {
	return ds.streamWaiting() && !ds.stream.queued && ds.parseRestIncomplete()
}

// parseRestIncomplete reports whether the unparsed text holds no
// complete tag (parseStep waits for more).
func (ds *docState) parseRestIncomplete() bool {
	return strings.IndexByte(ds.parseSrc[min(ds.parsePos, len(ds.parseSrc)):], '>') < 0
}
