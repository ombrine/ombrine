// Package wasm is the module representation and validator used by
// browser/wasm: types, imports, exports, globals, memories, tables,
// element and data segments, constant expressions, the opcode tables and
// function body validation (with bounded block nesting).
//
// It comes from wazero with the runtime parts removed and the browser's
// limits added; see wasm/internal/wazero/README.md. Only packages under
// wasm/ may import it. Package binary decodes modules into this form.
package wasm
