// Package leb128 decodes and encodes the LEB128 variable-length integers
// of the WebAssembly binary format, rejecting overlong and out-of-range
// encodings. It comes from wazero; see wasm/internal/wazero/README.md for
// the version and local changes.
package leb128
