package webgl

import (
	"bytes"
	"testing"

	"browser/platform/gpu/proto"
)

func refNormalizePresentRow(row []byte, alpha, premul bool) (opaque bool) {
	switch {
	case !alpha:
		for i := 3; i < len(row); i += 4 {
			row[i] = 255
		}
		return true
	case premul:
		opaque = true
		for i := 0; i+3 < len(row); i += 4 {
			a := row[i+3]
			if a < 255 {
				opaque = false
			}
			row[i] = min(row[i], a)
			row[i+1] = min(row[i+1], a)
			row[i+2] = min(row[i+2], a)
		}
		return opaque
	default:
		opaque = true
		for i := 0; i+3 < len(row); i += 4 {
			a := uint32(row[i+3])
			if a < 255 {
				opaque = false
			}
			row[i] = uint8((uint32(row[i])*a + 127) / 255)
			row[i+1] = uint8((uint32(row[i+1])*a + 127) / 255)
			row[i+2] = uint8((uint32(row[i+2])*a + 127) / 255)
		}
		return opaque
	}
}

func TestNormalizePresentRow(t *testing.T) {
	widths := []int{0, 1, 2, 7, 8, 9, 15, 16, 17, 31, 32, 33, 65}
	modes := []struct {
		name          string
		alpha, premul bool
	}{
		{"no_alpha", false, true},
		{"premul", true, true},
		{"straight", true, false},
	}
	patterns := []struct {
		name string
		fill func(b []byte)
	}{
		{"all_opaque", func(b []byte) {
			for i := 0; i < len(b); i += 4 {
				b[i], b[i+1], b[i+2], b[i+3] = byte(i*3), byte(i*5+1), byte(i*7+2), 255
			}
		}},
		{"all_zero", func(b []byte) {}},
		{"mixed_alpha", func(b []byte) {
			for i := 0; i < len(b); i += 4 {
				px := i / 4
				a := byte(255)
				if px%9 == 0 {
					a = 0
				} else if px%5 == 0 {
					a = byte((px * 37) % 255)
				}
				b[i], b[i+1], b[i+2], b[i+3] = byte(px*13+200), byte(px*29+100), byte(px*43+50), a
			}
		}},
		{"single_tail_translucent", func(b []byte) {
			for i := 0; i < len(b); i += 4 {
				b[i], b[i+1], b[i+2], b[i+3] = 200, 150, 100, 255
			}
			if len(b) >= 4 {
				b[len(b)-1] = 128
			}
		}},
	}
	for _, m := range modes {
		for _, p := range patterns {
			for _, w := range widths {
				got := make([]byte, w*4)
				p.fill(got)
				want := append([]byte(nil), got...)
				gotOp := normalizePresentRow(got, m.alpha, m.premul)
				wantOp := refNormalizePresentRow(want, m.alpha, m.premul)
				if !bytes.Equal(got, want) {
					t.Fatalf("%s/%s/w=%d: pixel mismatch", m.name, p.name, w)
				}
				if gotOp != wantOp {
					t.Fatalf("%s/%s/w=%d: opaque=%v, want %v", m.name, p.name, w, gotOp, wantOp)
				}
			}
		}
	}
}

func TestGPUPresentSingleShotUpTo16MiB(t *testing.T) {
	fc := newFakeConn()
	fc.pixel = [4]byte{120, 200, 80, 255}
	// 1920x1080 RGBA8 = 8,294,400 bytes (> 4 MiB gpuDLChunk, <= 16 MiB gpuPresentMax).
	c, err := New(Options{
		Version:    WebGL2,
		Attributes: ContextAttributes{Alpha: true, PremultipliedAlpha: true},
		Width:      1920,
		Height:     1080,
		GPU:        fc,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Release()

	c.ClearColor(0.5, 0.5, 0.5, 1)
	c.Clear(COLOR_BUFFER_BIT)
	fc.cmds = fc.cmds[:0]
	syncsBefore := fc.syncs

	img := c.Present()
	if img == nil || img.Rect.Dx() != 1920 || img.Rect.Dy() != 1080 {
		t.Fatalf("unexpected present image: %v", img)
	}
	if fc.syncs-syncsBefore != 1 {
		t.Fatalf("expected 1 Sync for 1080p OpPresent, got %d", fc.syncs-syncsBefore)
	}
	presents, reads := 0, 0
	for _, cmd := range fc.cmds {
		if cmd.op == proto.OpPresent {
			presents++
		}
		if cmd.op == proto.OpReadPixels {
			reads++
		}
	}
	if presents != 1 || reads != 0 {
		t.Fatalf("expected 1 OpPresent and 0 OpReadPixels, got presents=%d reads=%d", presents, reads)
	}
	if !c.Opaque() {
		t.Fatalf("expected Opaque()=true after clean opaque Present")
	}

	// Next clear should not re-emit full fixed-function state (OpPresent kept state valid).
	fc.cmds = fc.cmds[:0]
	c.Clear(COLOR_BUFFER_BIT)
	c.Flush()
	for _, cmd := range fc.cmds {
		if cmd.op == proto.OpBlendFuncSeparate || cmd.op == proto.OpViewport {
			t.Fatalf("unexpected redundant fixed-function op %v after OpPresent", cmd.op)
		}
	}
}

func TestGPUPresentFallsBackToStripsWhenDownloadTight(t *testing.T) {
	fc := newFakeConn()
	// Shrink fake shm so a 6 MiB single-shot fails Download while 4 MiB strips fit.
	fc.upSize = 1 << 20
	fc.shm = make([]byte, fc.upSize+(5<<20))
	fc.pixel = [4]byte{220, 100, 50, 128}

	// 1600x1000 RGBA8 = 6,400,000 bytes (> 5 MiB fake dl, <= 16 MiB gpuPresentMax).
	c, err := New(Options{
		Version:    WebGL2,
		Attributes: ContextAttributes{Alpha: true, PremultipliedAlpha: true},
		Width:      1600,
		Height:     1000,
		GPU:        fc,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Release()

	c.Clear(COLOR_BUFFER_BIT)
	fc.cmds = fc.cmds[:0]
	img := c.Present()
	if c.IsContextLost() || img == nil {
		t.Fatalf("strip fallback lost context or returned nil: %s", c.LossDetail())
	}
	// Premultiplied clamping: R=220 clamped to A=128.
	if img.Pix[0] != 128 || img.Pix[1] != 100 || img.Pix[2] != 50 || img.Pix[3] != 128 {
		t.Fatalf("unexpected pixel after strip read: %v", img.Pix[:4])
	}
	if c.Opaque() {
		t.Fatalf("expected Opaque()=false for alpha=128 frame")
	}
}

func TestGPUPageFlushGPUAndOpaque(t *testing.T) {
	fc := newFakeConn()
	fc.pixel = [4]byte{10, 20, 30, 255}
	page := NewPage(0)
	c, err := New(Options{
		Version:    WebGL2,
		Attributes: ContextAttributes{Alpha: false, PremultipliedAlpha: true},
		Width:      64,
		Height:     64,
		Page:       page,
		GPU:        fc,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Release()

	if !c.Opaque() {
		t.Fatalf("alpha:false context must report Opaque()=true even before Present")
	}
	fc.cmds = fc.cmds[:0]
	syncsBefore := fc.syncs
	c.Clear(COLOR_BUFFER_BIT)
	if len(fc.cmds) != 0 {
		t.Fatalf("expected commands buffered before FlushGPU, got %d", len(fc.cmds))
	}
	page.FlushGPU()
	if len(fc.cmds) == 0 {
		t.Fatalf("expected FlushGPU to send buffered commands")
	}
	if fc.syncs != syncsBefore {
		t.Fatalf("FlushGPU must not Sync (got %d syncs)", fc.syncs-syncsBefore)
	}
}
