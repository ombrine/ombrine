// Modified by the Ombrine project: see wasm/internal/wazero/README.md.

package binary

import (
	"bytes"
	"fmt"

	"browser/wasm/internal/wazero/api"
	"browser/wasm/internal/wazero/wasm"
)

// decodeMemory returns the api.Memory decoded with the WebAssembly 1.0 (20191205) Binary Format.
//
// See https://www.w3.org/TR/2019/REC-wasm-core-1-20191205/#binary-memory
func decodeMemory(
	r *bytes.Reader,
	enabledFeatures api.CoreFeatures,
	memorySizer func(minPages uint32, maxPages *uint32) (min, capacity, max uint32),
	memoryLimitPages uint32,
) (*wasm.Memory, error) {
	l, err := decodeLimits(r, enabledFeatures)
	if err != nil {
		return nil, err
	}
	shared := l.shared

	if shared {
		if !enabledFeatures.IsEnabled(api.CoreFeaturesThreads) {
			return nil, fmt.Errorf("shared memory requested but threads feature not enabled")
		}

		// This restriction may be lifted in the future.
		// https://webassembly.github.io/threads/core/binary/types.html#memory-types
		if !l.hasMax {
			return nil, fmt.Errorf("shared memory requires a maximum size to be specified")
		}
	}

	if l.is64 {
		// memory64: at most 2^48 pages are valid. Min/Max/Cap keep the
		// (clamped) uint32 view when the limits exceed it; the runtime
		// checks Min64/Max64 against its own limit.
		if l.min > wasm.MemoryLimitPages64 || (l.hasMax && l.max > wasm.MemoryLimitPages64) {
			return nil, fmt.Errorf("memory size must be at most %d pages (256 TiB)", wasm.MemoryLimitPages64)
		}
		if l.hasMax && l.min > l.max {
			return nil, fmt.Errorf("size minimum must not be greater than maximum")
		}
		mem := &wasm.Memory{Is64: true, Min64: l.min, Max64: l.max, IsMaxEncoded: l.hasMax, IsShared: shared}
		if l.min <= uint64(memoryLimitPages) && (!l.hasMax || l.max <= 0xffffffff) {
			var maxP *uint32
			if l.hasMax {
				m := uint32(l.max)
				maxP = &m
			}
			mem.Min, mem.Cap, mem.Max = memorySizer(uint32(l.min), maxP)
			if mem.Max > memoryLimitPages {
				mem.Max = memoryLimitPages
			}
			if mem.Cap > memoryLimitPages {
				mem.Cap = memoryLimitPages
			}
		} else {
			mem.Min, mem.Cap, mem.Max = clampU32(l.min), clampU32(l.min), clampU32(l.max)
			if !l.hasMax {
				mem.Max = memoryLimitPages
			}
		}
		return mem, nil
	}

	var maxP *uint32
	if l.hasMax {
		m := uint32(l.max)
		maxP = &m
	}
	min, capacity, max := memorySizer(uint32(l.min), maxP)
	mem := &wasm.Memory{Min: min, Cap: capacity, Max: max, IsMaxEncoded: maxP != nil, IsShared: shared,
		Min64: l.min, Max64: l.max}

	return mem, mem.Validate(memoryLimitPages)
}

func clampU32(v uint64) uint32 {
	if v > 0xffffffff {
		return 0xffffffff
	}
	return uint32(v)
}
