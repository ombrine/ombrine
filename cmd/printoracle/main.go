//go:build linux

// Command printoracle compares our print-to-PDF fragmentation with
// Chromium's (see internal/printoracle).
//
//	go run ./cmd/printoracle                     # ours vs Chromium, all cases
//	go run ./cmd/printoracle -run 'table|flex'   # some cases
//	go run ./cmd/printoracle -update -ours=false # record Chromium expectations
//	go run ./cmd/printoracle -chrome=false       # ours vs recorded expectations
//	go run ./cmd/printoracle -validate x.pdf     # check the PDF reader against poppler
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"regexp"

	"browser/internal/printoracle"
)

func main() {
	dir := flag.String("dir", "testdata/print", "case directory")
	run := flag.String("run", "", "regexp of case names")
	out := flag.String("out", "", "output directory for PDFs and failure PNGs")
	update := flag.Bool("update", false, "record Chromium summaries in <dir>/expect")
	ours := flag.Bool("ours", true, "run our engine")
	chrome := flag.Bool("chrome", true, "run Chromium (false: compare with recorded expectations)")
	ytol := flag.Float64("ytol", 0, "also compare first/last baselines within this many px")
	validate := flag.Bool("validate", false, "validate the PDF reader against pdftotext -bbox on the PDF arguments")
	dump := flag.Bool("dump", false, "print the extracted lines of the PDF arguments")
	flag.Parse()

	if *validate || *dump {
		bad := false
		for _, f := range flag.Args() {
			if *dump {
				b, err := os.ReadFile(f)
				if err == nil {
					var pages []printoracle.Page
					pages, err = printoracle.ExtractText(b)
					for i := range pages {
						fmt.Printf("--- page %d (%.1fx%.1f)\n", i+1, pages[i].W, pages[i].H)
						for _, l := range pages[i].Lines() {
							fmt.Printf("%7.1f %6.1f %5.1f  %s\n", l.Y, l.X, l.Size, l.Text)
						}
					}
				}
				if err != nil {
					fmt.Fprintf(os.Stderr, "%s: %v\n", f, err)
					bad = true
				}
				continue
			}
			rep, frac, err := printoracle.Validate(f)
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s: %v\n", f, err)
				bad = true
				continue
			}
			fmt.Print(rep)
			if n := printoracle.PDFInfoPages(f); n >= 0 {
				fmt.Printf("  pdfinfo pages: %d\n", n)
			}
			if frac < 0.99 {
				bad = true
			}
		}
		if bad {
			os.Exit(1)
		}
		return
	}

	o := printoracle.Options{Dir: *dir, Out: *out, Update: *update, Ours: *ours, Chrome: *chrome, YTol: *ytol, Log: os.Stdout}
	if *run != "" {
		re, err := regexp.Compile(*run)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		o.Filter = re
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	rs, err := printoracle.Run(ctx, o)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Print("\n" + printoracle.Table(rs))
	for _, r := range rs {
		if r.Status == "FAIL" || r.Status == "XPASS" || r.Status == "ERROR" {
			os.Exit(1)
		}
	}
}
