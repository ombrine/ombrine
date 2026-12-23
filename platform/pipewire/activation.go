package pipewire

import (
	"sync/atomic"
	"unsafe"
)

// Shared-memory layouts. Upstream calls struct pw_node_activation not
// ABI-stable, so everything that depends on it lives in this file.
//
// The layout matches src/pipewire/private.h of PipeWire 1.4 (activation
// version 1, PW_VERSION_NODE_ACTIVATION). The fields this client touches
// all sit in the first 560 bytes, which have kept their offsets since
// the 0.3 series: older servers had segment_owner[32] where 1.x has
// segment_owner[16] + prev_awake/finish + padding + client/server
// version + driver ids + flags, so on an old server server_version reads
// 0 (and we then do not write the version-1 fields).
//
//	off  size  field
//	  0     4  status (NOT_TRIGGERED 0, TRIGGERED 1, AWAKE 2, FINISHED 3, INACTIVE 4)
//	  4     4  version/pending_sync/pending_new_pos bits
//	  8    12  state[0] {int32 status, int32 required, int32 pending}
//	 20    12  state[1]
//	 32     8  signal_time (ns, CLOCK_MONOTONIC)
//	 40     8  awake_time
//	 48     8  finish_time
//	 56     8  prev_signal_time
//	 64   184  reposition (struct spa_io_segment)
//	248   184  segment
//	432    64  segment_owner[16]
//	496     8  prev_awake_time
//	504     8  prev_finish_time
//	512    28  padding[7]
//	540     4  client_version
//	544     4  server_version
//	548     4  active_driver_id
//	552     4  driver_id
//	556     4  flags
//	560  1688  position (struct spa_io_position)
//	...        sync_timeout, sync_left, cpu_load, xruns, command, reposition_owner
//	           (sizeof = 2312 in 1.4)
const (
	actStatus          = 0
	actState0Status    = 8
	actState0Pending   = 16
	actSignalTime      = 32
	actAwakeTime       = 40
	actFinishTime      = 48
	actClientVersion   = 540
	actServerVersion   = 544
	actActiveDriverID  = 548
	actMinSize         = 560 // everything above; smaller areas are refused
	actMaxSize         = 1 << 20
	activationVersion1 = 1

	statusNotTriggered = 0
	statusTriggered    = 1
	statusAwake        = 2
	statusFinished     = 3
	statusInactive     = 4

	// spa_io_position: the driver clock's id is clock.id at offset 4.
	positionClockID = 4
	positionMinSize = 8

	// struct spa_io_buffers {int32 status; uint32 buffer_id}
	ioBuffersSize = 8

	// struct spa_chunk {uint32 offset, size; int32 stride, flags}
	chunkSize = 16
	// struct spa_meta_header {uint32 flags, offset; int64 pts, dts_offset; uint64 seq}
	metaHeaderSize = 32
	// struct spa_meta_region {int32 x, y; uint32 width, height}
	metaRegionSize = 16

	maxBuffers  = 32 // buffers per port mix we accept (protocol limit 64)
	maxMetas    = 16
	maxDatas    = 4 // planes per buffer we accept (protocol limit 64)
	maxMixes    = 8
	maxTargets  = 64
	maxMemBlock = 64 // live AddMem blocks
)

// shm is a mapped shared-memory area written concurrently by the server.
// All accesses are bounds-checked and use atomics for the words the
// scheduling protocol updates.
type shm []byte

func (m shm) ok(off, n int) bool { return off >= 0 && n >= 0 && off <= len(m)-n }

func (m shm) u32p(off int) *uint32 {
	if !m.ok(off, 4) {
		return nil
	}
	p := unsafe.Pointer(&m[off])
	if uintptr(p)%4 != 0 {
		return nil
	}
	return (*uint32)(p)
}

func (m shm) load32(off int) uint32 {
	if p := m.u32p(off); p != nil {
		return atomic.LoadUint32(p)
	}
	return 0
}

func (m shm) store32(off int, v uint32) {
	if p := m.u32p(off); p != nil {
		atomic.StoreUint32(p, v)
	}
}

func (m shm) cas32(off int, old, v uint32) bool {
	if p := m.u32p(off); p != nil {
		return atomic.CompareAndSwapUint32(p, old, v)
	}
	return false
}

func (m shm) swap32(off int, v uint32) uint32 {
	if p := m.u32p(off); p != nil {
		return atomic.SwapUint32(p, v)
	}
	return 0
}

// dec32 atomically decrements a signed counter and returns the new value.
func (m shm) dec32(off int) int32 {
	if p := m.u32p(off); p != nil {
		return int32(atomic.AddUint32(p, ^uint32(0)))
	}
	return 1
}

func (m shm) store64(off int, v uint64) {
	if !m.ok(off, 8) {
		return
	}
	p := unsafe.Pointer(&m[off])
	if uintptr(p)%8 != 0 {
		return
	}
	atomic.StoreUint64((*uint64)(p), v)
}

// activation is a mapped pw_node_activation.
type activation struct{ m shm }

func validActivationSize(n int) bool { return n >= actMinSize && n <= actMaxSize }

func (a activation) serverVersion() uint32 { return a.m.load32(actServerVersion) }

// target is a node our node triggers when it finished (from
// SetActivation).
type target struct {
	id  uint32
	act activation
	fd  int // eventfd to signal
}

// trigger decrements the target's pending counter and wakes it when we
// were the last dependency (trigger_target_v1 / _v0). It returns true
// when the eventfd must be written.
func (t *target) trigger(nsec uint64) bool {
	if t.act.m.dec32(actState0Pending) != 0 {
		return false
	}
	if t.act.serverVersion() >= activationVersion1 {
		if !t.act.m.cas32(actStatus, statusNotTriggered, statusTriggered) {
			return false
		}
	} else {
		t.act.m.store32(actStatus, statusTriggered)
	}
	t.act.m.store64(actSignalTime, nsec)
	return true
}

// ioArea is a mapped struct spa_io_buffers.
type ioArea struct{ m shm }

func (io ioArea) status() uint32   { return io.m.load32(0) }
func (io ioArea) bufferID() uint32 { return io.m.load32(4) }
func (io ioArea) set(status, id uint32) {
	io.m.store32(4, id)
	io.m.store32(0, status)
}
