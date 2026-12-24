// Modified by the Ombrine project: see wasm/internal/wazero/README.md.

package binary

import (
	"bytes"
	"fmt"
	"io"
	"unicode/utf8"

	"browser/wasm/internal/wazero/leb128"
	"browser/wasm/internal/wazero/wasm"
)

func decodeValueTypes(r *bytes.Reader, num uint32) ([]wasm.ValueType, error) {
	if num == 0 {
		return nil, nil
	}

	if err := checkVec(r, num, maxParams, "value types"); err != nil {
		return nil, err
	}
	ret := make([]wasm.ValueType, 0, num)
	for i := uint32(0); i < num; i++ {
		vt, err := decodeValueType(r)
		if err != nil {
			return nil, err
		}
		ret = append(ret, vt)
	}
	return ret, nil
}

// decodeValueType decodes one value type: a one-byte type (numeric, vector
// or abstract reference shorthand) or 0x63/0x64 and a heap type.
func decodeValueType(r *bytes.Reader) (wasm.ValueType, error) {
	b, err := r.ReadByte()
	if err != nil {
		return 0, err
	}
	switch {
	case wasm.IsValueTypeByte(b):
		return wasm.ValueType(b), nil
	case b == wasm.RefPrefixNullable || b == wasm.RefPrefixNonNullable:
		return decodeRefType(r, b == wasm.RefPrefixNullable)
	default:
		return 0, fmt.Errorf("invalid value type: %d", b)
	}
}

// decodeRefType decodes a heap type from r and returns the corresponding
// ValueType with the given nullability. Abstract nullable refs are their
// short forms ((ref null func) is funcref).
func decodeRefType(r *bytes.Reader, nullable bool) (wasm.ValueType, error) {
	ht, _, err := leb128.DecodeInt33AsInt64(r)
	if err != nil {
		return 0, fmt.Errorf("read ref heap type: %w", err)
	}
	h, err := wasm.HeapTypeFromS33(ht)
	if err != nil {
		return 0, err
	}
	return wasm.MakeRefType(h, nullable), nil
}

// decodeUTF8 decodes a size prefixed string from the reader, returning it and the count of bytes read.
// contextFormat and contextArgs apply an error format when present
func decodeUTF8(r *bytes.Reader, contextFormat string, contextArgs ...interface{}) (string, uint32, error) {
	size, sizeOfSize, err := leb128.DecodeUint32(r)
	if err != nil {
		return "", 0, fmt.Errorf("failed to read %s size: %w", fmt.Sprintf(contextFormat, contextArgs...), err)
	}

	if size == 0 {
		return "", uint32(sizeOfSize), nil
	}

	if err := checkVec(r, size, maxStringLen, "name bytes"); err != nil {
		return "", 0, err
	}
	buf := make([]byte, size)
	if _, err = io.ReadFull(r, buf); err != nil {
		return "", 0, fmt.Errorf("failed to read %s: %w", fmt.Sprintf(contextFormat, contextArgs...), err)
	}

	if !utf8.Valid(buf) {
		return "", 0, fmt.Errorf("%s is not valid UTF-8", fmt.Sprintf(contextFormat, contextArgs...))
	}

	ret := string(buf)
	return ret, size + uint32(sizeOfSize), nil
}
