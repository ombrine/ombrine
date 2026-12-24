//go:build linux

package oracle

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// serveEchoReferer answers /oracle/echo-referer with the Referer header
// the request carried (testdata/oracle/websec/referrer-*). Query
// parameters:
//
//	k     key the value is recorded under (default "r")
//	rp    Referrer-Policy header of the response
//	to    redirect (302) there instead of answering
//	fmt   js (default): script setting self.REF[k] = referer
//	      text: the referer as text/plain (Access-Control-Allow-Origin: *)
//	      html: a document posting {k, hdr: referer, doc: document.referrer}
//	            to its parent and opener
//	      img: an SVG image len(referer)+1 px wide
func serveEchoReferer(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if rp := q.Get("rp"); rp != "" {
		w.Header().Set("Referrer-Policy", rp)
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if to := q.Get("to"); to != "" {
		http.Redirect(w, r, to, http.StatusFound)
		return
	}
	k := q.Get("k")
	if k == "" {
		k = "r"
	}
	ref := r.Header.Get("Referer")
	js := func(v any) string {
		b, _ := json.Marshal(v)
		// keep the value inert inside a <script> element
		return strings.ReplaceAll(string(b), "<", "\\u003c")
	}
	switch q.Get("fmt") {
	case "text":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, ref)
	case "html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!doctype html><title>echo</title><script>var m={k:%s,hdr:%s,doc:document.referrer};"+
			"try{if(parent!==window)parent.postMessage(m,\"*\")}catch(e){}"+
			"try{if(opener)opener.postMessage(m,\"*\")}catch(e){}</script>", js(k), js(ref))
	case "img":
		w.Header().Set("Content-Type", "image/svg+xml")
		fmt.Fprintf(w, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="1"/>`, len(ref)+1)
	default:
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		fmt.Fprintf(w, "(self.REF=self.REF||{})[%s]=%s;", js(k), js(ref))
	}
}
