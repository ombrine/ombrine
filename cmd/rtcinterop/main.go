package main

import (
	"fmt"
	"os"
)

func usage() {
	fmt.Fprintln(os.Stderr, "usage: rtcinterop probe [flags] | probe -diff a.json b.json | call [flags]")
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	code := 0
	switch os.Args[1] {
	case "probe":
		code, err = probeMain(os.Args[2:])
	case "call":
		code, err = callMain(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "rtcinterop:", err)
		os.Exit(1)
	}
	os.Exit(code)
}
