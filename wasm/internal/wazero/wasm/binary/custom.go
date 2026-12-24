// Modified by the Ombrine project: see wasm/internal/wazero/README.md.

package binary

import (
	"bytes"
	"fmt"
	"io"

	"browser/wasm/internal/wazero/wasm"
)

// decodeCustomSection deserializes the data **not** associated with the "name" key in SectionIDCustom.
//
// See https://www.w3.org/TR/2019/REC-wasm-core-1-20191205/#custom-section%E2%91%A0
func decodeCustomSection(r *bytes.Reader, name string, limit uint64) (result *wasm.CustomSection, err error) {
	if limit > uint64(r.Len()) {
		return nil, fmt.Errorf("custom section %s: unexpected end", name)
	}
	buf := make([]byte, limit)
	if limit > 0 { // bytes.Reader.Read reports io.EOF for an empty read at the end
		_, err = io.ReadFull(r, buf)
	}

	result = &wasm.CustomSection{
		Name: name,
		Data: buf,
	}

	return
}
