package main

import (
	"context"
	"flag"
	"fmt"
	"time"

	"browser/engine"
	"browser/reader"
)

// Reader view flags of -dump and -text.
var (
	readerDump  = flag.Bool("reader", false, "-dump / -text: open or print the page's article in reader view (no navigation, ads or comments)")
	markdownOut = flag.Bool("markdown", false, "-dump -reader: print the article as Markdown")
)

// dumpReader implements -dump -reader: with -markdown it prints the
// article as Markdown (done), otherwise it switches the page to its
// reader view, which runDump then prints as text. Without an article,
// or when the reader view does not open before ctx's deadline, it fails
// with exit status 1.
func dumpReader(ctx context.Context, p *engine.Page) (code int, done bool) {
	var a *reader.Article
	err := reader.ErrNoArticle
	if !p.Do(ctx, func(d *engine.Doc) { a, err = d.ReaderArticle() }) {
		err = ctx.Err()
	}
	if err != nil {
		warn("reader view:", err)
		return 1, true
	}
	if *markdownOut {
		fmt.Print(stdoutSafe(a.Markdown(0)))
		return 0, true
	}
	p.SetReader(true)
	for !p.ReaderState().Active {
		if ctx.Err() != nil {
			warn("reader view did not open")
			return 1, true
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := p.WaitIdle(ctx); err != nil {
		p.Abandon() // render what is there
	}
	return 0, false
}
