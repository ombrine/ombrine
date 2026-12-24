// Command mksite builds the static website of Ombrine (ombrine.org) from
// website/ and the user manual in docs/.
//
//	go run ./cmd/mksite -o _site
//
// The output is plain HTML and CSS with no scripts and no external
// requests; see website/README.md. After writing it, mksite checks it
// (links, images, fragments, policy) and exits with status 1 on a
// problem.
package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	out := flag.String("o", "_site", "output `directory` (created if needed; existing files are overwritten)")
	root := flag.String("root", ".", "repository root `directory`")
	check := flag.Bool("check", true, "check the generated site")
	flag.StringVar(&repoBranch, "branch", repoBranch, "GitHub `branch` that links to repository files point to")
	flag.Parse()
	s, err := build(*root, *out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "mksite:", err)
		os.Exit(1)
	}
	for _, w := range s.warnings {
		fmt.Fprintln(os.Stderr, "mksite: warning:", w)
	}
	if *check {
		problems, err := checkSite(*out)
		if err != nil {
			fmt.Fprintln(os.Stderr, "mksite:", err)
			os.Exit(1)
		}
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, "mksite: check:", p)
		}
		if len(problems) > 0 {
			os.Exit(1)
		}
	}
	fmt.Printf("mksite: wrote %d pages to %s\n", len(s.written), *out)
}
