//go:build !linux || android || nogpu

package helper

import (
	"os"

	phelper "browser/platform/helper"
)

// IsHelperInvocation reports whether os.Args[1] is the helper marker.
func IsHelperInvocation() bool { return phelper.IsInvocation() }

// Main exits: there are no helpers here.
func Main() {
	phelper.RunIfHelper()
	os.Exit(2)
}

// MainWithFake exits like Main.
func MainWithFake(fake Backend) { Main() }
