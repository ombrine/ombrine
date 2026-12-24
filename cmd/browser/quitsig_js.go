//go:build js

package main

import "os"

// quitSignals: none in a web page (no on-disk profile there).
var quitSignals []os.Signal
