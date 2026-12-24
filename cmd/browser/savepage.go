package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"browser/engine"
	"browser/pagesave"
)

// Headless page saving: -save-page FILE (format from the extension or
// -format) and -dump -format=mhtml|pdf|html (to standard output).
var (
	savePageOut = flag.String("save-page", "", "save the page to this file (headless) and exit: .mhtml/.mht = single file, .html = webpage complete (with a _files folder), .txt = text; -format overrides")
	outFormat   = flag.String("format", "", "output format: with -dump, text (default), json (text, links and form controls), mhtml, pdf or html (the original source) to standard output; with -save-page, mhtml, complete, html or text")
)

// headlessSave reports whether a save flag asks for a headless run.
func headlessSave() bool {
	if *savePageOut != "" {
		return true
	}
	f := strings.ToLower(*outFormat)
	return *dumpMode && f != "" && f != "text" && f != "json" // json: text.go (dumpjson.go)
}

// saveFormatFor returns the engine format and whether it is a PDF.
func saveFormatFor(name, flagFormat string) (engine.SaveFormat, bool, error) {
	f := strings.ToLower(flagFormat)
	if f == "" {
		switch strings.ToLower(filepath.Ext(name)) {
		case ".mhtml", ".mht":
			f = "mhtml"
		case ".txt":
			f = "text"
		case ".pdf":
			f = "pdf"
		default:
			f = "complete"
		}
	}
	switch f {
	case "mhtml":
		return engine.SaveMHTML, false, nil
	case "complete":
		return engine.SaveComplete, false, nil
	case "html":
		return engine.SaveHTMLOnly, false, nil
	case "text":
		return engine.SaveText, false, nil
	case "pdf":
		return 0, true, nil
	}
	return 0, false, fmt.Errorf("unknown -format %q (mhtml, complete, html, text, pdf)", flagFormat)
}

// writeHeadlessSave saves p as the flags ask.
func writeHeadlessSave(p *engine.Page) int {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	toStdout := *savePageOut == ""
	format, isPDF, err := saveFormatFor(*savePageOut, *outFormat)
	if err == nil && toStdout && format == engine.SaveComplete && !isPDF {
		err = fmt.Errorf("-format complete needs -save-page FILE")
	}
	if err != nil {
		warn(err)
		return 2
	}
	var data []byte
	var files []engine.SavedFile
	folder := ""
	if isPDF {
		data, _, err = p.PrintToPDF(ctx, engine.PrintSettings{HeaderFooter: !*printNoHF, Background: *printBackgrounds, PreferCSSPageSize: true})
	} else {
		if !toStdout {
			folder = pagesave.FolderName(filepath.Base(*savePageOut))
		}
		var sp *engine.SavedPage
		if sp, err = p.SavePage(ctx, engine.SaveOptions{Format: format, Folder: folder}); err == nil {
			data, files = sp.Data, sp.Files
		}
	}
	if err != nil {
		warn("save failed:", err)
		return 1
	}
	if toStdout {
		if st, err := os.Stdout.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			// a terminal: page bytes would carry escape sequences to it
			if isPDF || !utf8.Valid(data) {
				warn("not writing binary output to a terminal (redirect it to a file, or use -save-page FILE.pdf)")
				return 1
			}
			data = []byte(stdoutSafe(string(data))) // text.go
		}
		if _, err := os.Stdout.Write(data); err != nil {
			return 1
		}
		return 0
	}
	if err := os.WriteFile(*savePageOut, data, 0o644); err != nil {
		warn(err)
		return 1
	}
	if len(files) > 0 {
		dir := filepath.Join(filepath.Dir(*savePageOut), folder)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			warn(err)
			return 1
		}
		for _, f := range files {
			if f.Name == "" || f.Name != filepath.Base(f.Name) || strings.HasPrefix(f.Name, ".") {
				continue
			}
			if err := os.WriteFile(filepath.Join(dir, f.Name), f.Data, 0o644); err != nil {
				warn(err)
				return 1
			}
		}
	}
	warnf("saved %s (%d resource files)\n", *savePageOut, len(files))
	return 0
}
