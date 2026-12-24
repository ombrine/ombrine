// Package binary decodes the WebAssembly binary format into the module
// representation of package wasm (DecodeModule). Every vector count is
// checked against the remaining input before allocating, and the
// WebAssembly JS API implementation limits apply (limits_browser.go).
// It comes from wazero; see wasm/internal/wazero/README.md.
package binary
