//go:build ignore

// credits_gen copies THIRD_PARTY_NOTICES.md from the repository root to
// credits_notices.md, which about:credits embeds (credits.go). Run it
// with `go generate ./engine` after editing the root file.
package main

import (
	"log"
	"os"
)

func main() {
	b, err := os.ReadFile("../THIRD_PARTY_NOTICES.md")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile("credits_notices.md", b, 0o644); err != nil {
		log.Fatal(err)
	}
}
