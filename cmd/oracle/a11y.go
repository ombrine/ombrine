//go:build linux

package main

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"browser/internal/oracle"
)

// runA11yDump prints Chromium's accessibility tree of url (role, name,
// DOM path) for calibrating the a11y comparison.
func runA11yDump(url, chrome, tmp string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	exe := chrome
	if exe == "" {
		exe = oracle.FindChromium()
	}
	ch, err := oracle.LaunchChrome(exe, tmp)
	if err != nil {
		fmt.Fprintln(os.Stderr, "oracle:", err)
		return 1
	}
	defer ch.Close()
	tab, err := ch.NewTab(ctx, 800, 800)
	if err != nil {
		fmt.Fprintln(os.Stderr, "oracle:", err)
		return 1
	}
	defer tab.Close()
	if err := tab.Navigate(ctx, url); err != nil {
		fmt.Fprintln(os.Stderr, "oracle:", err)
		return 1
	}
	time.Sleep(1500 * time.Millisecond)
	nodes, err := oracle.ChromeAXTree(ctx, tab)
	if err != nil {
		fmt.Fprintln(os.Stderr, "oracle:", err)
		return 1
	}
	for _, n := range nodes {
		ig := ""
		if n.Ignored {
			ig = " (ignored)"
		}
		fmt.Printf("%s%s %q  <%s> %s%s\n", strings.Repeat("  ", n.Depth), n.Role, n.Name, n.Tag, n.Path, ig)
	}
	return 0
}

func runA11yCompare(corpus, filter, urls, chrome, tmp, report string, verbose bool) int {
	opts := oracle.A11yOptions{Corpus: corpus, Chrome: chrome, TmpRoot: tmp, Log: os.Stderr}
	if filter != "" {
		re, err := regexp.Compile(filter)
		if err != nil {
			fmt.Fprintln(os.Stderr, "oracle: bad -filter:", err)
			return 2
		}
		opts.Filter = re
	}
	if urls != "" {
		b, err := os.ReadFile(urls)
		if err != nil {
			fmt.Fprintln(os.Stderr, "oracle:", err)
			return 2
		}
		for _, l := range strings.Split(string(b), "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
				opts.URLs = append(opts.URLs, l)
			}
		}
	}
	rep, err := oracle.RunA11y(context.Background(), opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "oracle:", err)
		return 1
	}
	rep.WriteText(os.Stdout, verbose)
	if report != "" {
		if err := rep.WriteJSON(report); err != nil {
			fmt.Fprintln(os.Stderr, "oracle:", err)
			return 1
		}
	}
	return 0
}
