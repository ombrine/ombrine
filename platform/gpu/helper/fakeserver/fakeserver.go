//go:build linux && !android

// Fakeserver is a GPU-less stand-in for the helper's GLES server,
// for tests of the helper process, the sandbox and the client: it speaks
// the real protocol over the real socket and shared memory, keeps
// per-context reply state like the real server, and implements the test
// ops. It is linked only into test binaries (helper.MainWithFake).
//
// Fake behaviour that tests rely on:
//   - OpBufferData appends one result word: the FNV-1a hash of its upload
//     bytes (checks the upload ring end to end).
//   - OpGetBufferSubData, OpReadPixels and OpPresent fill their download
//     Ref with bytes (i + 7*ctx) & 0xFF.
//   - OpQueryResult appends (1, name); OpFenceStatus appends 1.
//   - OpTestHang: 0 sleeps forever, 1 crashes (nil dereference), 2 spins
//     the CPU forever (a stand-in for an infinite GPU loop).
//   - OpTestProbe appends the escape probe results.
package fakeserver

import (
	"syscall"
	"time"

	"browser/platform/gpu/helper"
	"browser/platform/gpu/proto"
)

// New is a helper.Backend.
func New(o helper.InitOptions) (helper.Server, *proto.Ready, error) {
	return &server{}, &proto.Ready{
		GLVendor: "fake", GLRenderer: "fake GPU", GLVersion: "OpenGL ES 3.0 fake", EGLVendor: "fake",
		Robust: true, Limits: map[string]int64{"MAX_TEXTURE_SIZE": 4096},
		Info: map[string]string{"device": o.DeviceHint},
	}, nil
}

type ctxState struct {
	status   proto.Status
	failedOp proto.Op
	results  []uint32
}

type server struct{}

func (s *server) Warm() error { return nil }

var sink *int

func (s *server) Serve(sock int, shm []byte, up, down uint32, o helper.ServeOptions) error {
	if uint64(len(shm)) < uint64(up)+uint64(down) {
		return syscall.EINVAL
	}
	ctxs := map[uint32]*ctxState{}
	var cur *ctxState
	var curID uint32
	buf := make([]byte, proto.MaxMessage+4)
	var dec proto.Decoder
	var out []byte
	for {
		n, err := syscall.Read(sock, buf)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n == 0 {
			return nil // the browser closed the connection
		}
		t0 := time.Now()
		if n > proto.MaxMessage || dec.Reset(buf[:n]) != nil {
			if cur != nil && cur.status == proto.StatusOK {
				cur.status, cur.failedOp = proto.StatusBadCommand, proto.OpNop
			}
			continue
		}
		cur, curID = nil, 0
		fail := func(st proto.Status, op proto.Op) {
			if cur != nil && cur.status == proto.StatusOK {
				cur.status, cur.failedOp = st, op
			}
		}
		result := func(w ...uint32) {
			if cur != nil && len(cur.results)+len(w) <= proto.MaxResults {
				cur.results = append(cur.results, w...)
			}
		}
		fill := func(off, ln uint32) {
			r := proto.Ref{Off: off, Len: ln}
			if !r.Valid(up, down) {
				fail(proto.StatusBadRef, proto.OpNop)
				return
			}
			b := shm[off : off+ln]
			for i := range b {
				b[i] = byte(uint32(i) + 7*curID)
			}
		}
		for {
			op, a, ok, err := dec.Next()
			if err != nil {
				fail(proto.StatusBadCommand, op)
				break
			}
			if !ok {
				break
			}
			if cur == nil && op != proto.OpContext && op != proto.OpCreateContext && op != proto.OpNop && op != proto.OpPing {
				continue // no context: dropped (the real server reports StatusNoContext per context)
			}
			switch op {
			case proto.OpNop, proto.OpPing:
			case proto.OpContext:
				c, ok := ctxs[a[0]]
				if !ok {
					c = &ctxState{}
					if len(ctxs) >= proto.MaxContexts {
						c.status = proto.StatusBadValue
					} else {
						ctxs[a[0]] = c
					}
				}
				cur, curID = c, a[0]
			case proto.OpCreateContext: // creates the context and makes it current
				if _, ok := ctxs[a[0]]; !ok && len(ctxs) < proto.MaxContexts {
					ctxs[a[0]] = &ctxState{}
				}
				if c, ok := ctxs[a[0]]; ok {
					cur, curID = c, a[0]
				}
				if a[1] != 1 && a[1] != 2 || a[3] > proto.MaxDim || a[4] > proto.MaxDim {
					fail(proto.StatusBadValue, op)
				}
			case proto.OpDestroyContext:
				delete(ctxs, a[0])
			case proto.OpBufferData:
				r := proto.Ref{Off: a[3], Len: a[4]}
				if !r.Valid(0, up) || r.Len > a[1] {
					fail(proto.StatusBadRef, op)
					break
				}
				h := uint32(2166136261)
				for _, c := range shm[r.Off : r.Off+r.Len] {
					h = (h ^ uint32(c)) * 16777619
				}
				result(h)
			case proto.OpGetBufferSubData:
				fill(a[2], a[3])
			case proto.OpReadPixels:
				fill(a[6], a[7])
			case proto.OpPresent:
				fill(a[0], a[1])
			case proto.OpQueryResult:
				result(1, a[0])
			case proto.OpFenceStatus:
				result(1)
			case proto.OpTestHang:
				if !o.TestMode {
					fail(proto.StatusUnsupported, op)
					break
				}
				switch a[0] {
				case 0:
					for {
						time.Sleep(time.Hour)
					}
				case 1:
					*sink = 1
				default:
					x := uint64(1)
					for x != 0 { // full-period LCG: 2^64 steps
						x = x*6364136223846793005 + 1442695040888963407
					}
				}
			case proto.OpTestProbe:
				if !o.TestMode || o.Probe == nil {
					fail(proto.StatusUnsupported, op)
					break
				}
				result(o.Probe()...)
			case proto.OpReply:
				rep := proto.Reply{Token: a[0], Status: cur.status, FailedOp: cur.failedOp,
					HelperNS: uint64(time.Since(t0)), Results: cur.results}
				out = proto.AppendReply(out[:0], &rep)
				cur.status, cur.failedOp, cur.results = proto.StatusOK, 0, cur.results[:0]
				for {
					_, err := syscall.Write(sock, out)
					if err == syscall.EINTR {
						continue
					}
					if err != nil {
						return nil
					}
					break
				}
			default:
				// Accepted and ignored: no GPU.
			}
		}
	}
}
