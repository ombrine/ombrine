// Command signald runs the WebRTC test signaling server and test pages
// (package internal/rtctest/signal) on a test host. Test-only.
package main

import (
	"flag"
	"log"
	"net/http"
	"time"

	"browser/internal/rtctest/signal"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8089", "listen address")
	corpus := flag.String("corpus-dir", "", "enable POST /corpus and write SDP files here")
	verbose := flag.Bool("v", false, "log relay diagnostics")
	flag.Parse()
	cfg := signal.Config{CorpusDir: *corpus}
	if *verbose || *corpus != "" {
		cfg.Logf = log.Printf
	}
	srv := &http.Server{
		Addr:              *addr,
		Handler:           signal.New(cfg).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("signald listening on http://%s/", *addr)
	log.Fatal(srv.ListenAndServe())
}
