//go:build js && wasm

package netload

// oNonblock: js/wasm has no FIFOs or devices to block on.
const oNonblock = 0
