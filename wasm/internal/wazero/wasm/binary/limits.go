// Modified by the Ombrine project: see wasm/internal/wazero/README.md.

package binary

import (
	"bytes"
	"fmt"

	"browser/wasm/internal/wazero/api"
	"browser/wasm/internal/wazero/leb128"
)

// limits is a decoded `limits`: flag bit 0 = max present, bit 1 = shared
// (threads), bit 2 = 64-bit address type (memory64/table64).
type limits struct {
	min, max uint64
	hasMax   bool
	shared   bool
	is64     bool
}

// decodeLimits reads limits. 64-bit limits need memory64; the bounds of
// 32-bit ones are u32.
func decodeLimits(r *bytes.Reader, f api.CoreFeatures) (l limits, err error) {
	var flag byte
	if flag, err = r.ReadByte(); err != nil {
		err = fmt.Errorf("read leading byte: %v", err)
		return
	}
	if flag > 0x07 || (flag >= 0x04 && !f.IsEnabled(api.CoreFeaturesMemory64)) {
		err = fmt.Errorf("%v for limits: %#x not in (0x00, 0x01, 0x02, 0x03)", ErrInvalidByte, flag)
		return
	}
	l.hasMax = flag&1 != 0
	l.shared = flag&2 != 0
	l.is64 = flag&4 != 0
	read := func() (uint64, error) {
		if l.is64 {
			v, _, err := leb128.DecodeUint64(r)
			return v, err
		}
		v, _, err := leb128.DecodeUint32(r)
		return uint64(v), err
	}
	if l.min, err = read(); err != nil {
		err = fmt.Errorf("read min of limit: %v", err)
		return
	}
	if l.hasMax {
		if l.max, err = read(); err != nil {
			err = fmt.Errorf("read max of limit: %v", err)
		}
	}
	return
}

// decodeLimitsType returns 32-bit limits (min, max) decoded with the
// WebAssembly 1.0 (20191205) Binary Format, extended by the threads
// proposal's shared flag.
func decodeLimitsType(r *bytes.Reader) (min uint32, max *uint32, shared bool, err error) {
	l, err := decodeLimits(r, 0)
	if err != nil {
		return 0, nil, false, err
	}
	min = uint32(l.min)
	if l.hasMax {
		m := uint32(l.max)
		max = &m
	}
	return min, max, l.shared, nil
}
