//go:build js && wasm

package download

// DefaultDir: a page-hosted (js/wasm) browser has no Downloads folder.
func DefaultDir() string { return "" }
