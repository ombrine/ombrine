//go:build linux

package perfbench

import "browser/internal/gctune"

// The child configures the Go runtime like cmd/browser does, so that GC
// costs are measured as users get them.
func init() { childRuntimeSetup = func() { gctune.Start(gctune.Config{}) } }
