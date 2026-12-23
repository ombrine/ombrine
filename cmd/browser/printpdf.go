package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"browser/engine"
)

// Headless print to PDF (-print-to-pdf, as Chromium's --print-to-pdf).
var (
	printPDFOut      = flag.String("print-to-pdf", "", "print the page to this PDF file (headless; Letter, default margins)")
	printNoHF        = flag.Bool("no-pdf-header-footer", false, "omit the date/title header and URL/page footer (-print-to-pdf)")
	printBackgrounds = flag.Bool("pdf-background", false, "print background colors and images (-print-to-pdf)")
)

// writePrintPDF prints p to *printPDFOut.
func writePrintPDF(p *engine.Page) int {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, info, err := p.PrintToPDF(ctx, engine.PrintSettings{HeaderFooter: !*printNoHF, Background: *printBackgrounds, PreferCSSPageSize: true})
	if err != nil {
		fmt.Fprintln(os.Stderr, "browser: print to PDF failed:", err)
		return 1
	}
	if err := os.WriteFile(*printPDFOut, out, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "browser:", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "browser: wrote %d pages to %s\n", len(info.Selected), *printPDFOut)
	return 0
}
