package binary

// browser-go: implementation limits enforced while decoding. They are the
// limits of the WebAssembly JS API ("Limits" in the JS API spec, shared by
// all browser engines), plus a check that a vector's element count does not
// exceed the remaining input (every element takes at least one byte), so no
// allocation sized from the input can exceed a small multiple of the input.

import (
	"bytes"
	"fmt"
)

// Limits from the WebAssembly JS API.
const (
	MaxModuleSize       = 1 << 30
	maxTypes            = 1000000
	maxFunctions        = 1000000
	maxImports          = 100000
	maxExports          = 100000
	maxGlobals          = 1000000
	maxDataSegments     = 100000
	maxTables           = 100000
	maxElementSegments  = 100000
	maxTableInitEntries = 10000000
	maxCustomSections   = 10000
	maxStringLen        = 100000
	maxFunctionSize     = 7654321
	maxParams           = 1000
	maxResults          = 1000
	maxLocals           = 50000
	maxNames            = 10000000
)

// checkVec rejects a vector count above max or above the remaining input.
func checkVec(r *bytes.Reader, n uint32, max uint32, what string) error {
	if n > max {
		return fmt.Errorf("too many %s: %d (limit %d)", what, n, max)
	}
	if int64(n) > int64(r.Len()) {
		return fmt.Errorf("%s count %d exceeds the remaining input: unexpected end", what, n)
	}
	return nil
}
