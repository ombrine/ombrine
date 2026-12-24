package hw_test

import (
	"encoding/binary"
	"errors"
	"os"
	"testing"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/av1"
	"browser/media/codec/video/hw"
)

// av1Backend is a fake hardware AV1 backend whose decoders fail at the
// failAt-th Decode call (0 = never) and otherwise output one gray frame
// per shown frame.
type av1Backend struct {
	failAt int
	calls  int
	opened int
	tiles  int
}

func (b *av1Backend) Name() string { return "fakeav1" }
func (b *av1Backend) Probe() ([]hw.Capability, error) {
	return []hw.Capability{{Codec: media.CodecAV1, Accel: hw.AccelHardware, Profiles: []int{0}, BitDepths: []int{8, 10},
		MaxWidth: 4096, MaxHeight: 4096}}, nil
}
func (b *av1Backend) NewDecoder(c hw.Capability, cfg hw.DecoderConfig) (hw.Decoder, error) {
	b.opened++
	return &av1FakeDec{b: b}, nil
}
func (b *av1Backend) NewEncoder(c hw.Capability) (video.Encoder, error) {
	return nil, video.ErrUnsupported
}

type av1FakeDec struct{ b *av1Backend }

func (d *av1FakeDec) Decode(au *hw.AccessUnit) ([]*video.Frame, error) {
	d.b.calls++
	if d.b.failAt > 0 && d.b.calls == d.b.failAt {
		return nil, errors.New("fake driver failure")
	}
	if au.AV1 == nil || au.AV1.TU == nil || au.AV1.TU.Seq == nil {
		return nil, errors.New("unit without headers")
	}
	var out []*video.Frame
	for _, f := range au.AV1.TU.Frames {
		h := &f.Header
		if !h.ShowExistingFrame {
			if len(f.Tiles) != h.TileCols*h.TileRows {
				return nil, errors.New("tile count")
			}
			for _, tl := range f.Tiles {
				if tl.Offset < 0 || tl.Offset+tl.Size > len(au.Data) {
					return nil, errors.New("tile outside the sample")
				}
				d.b.tiles++
			}
		}
		if h.ShowFrame || h.ShowExistingFrame {
			fr, err := hw.NewFrame(h.UpscaledWidth, h.FrameHeight, au.PTS)
			if err != nil {
				return out, err
			}
			out = append(out, fr)
		}
	}
	return out, nil
}
func (d *av1FakeDec) Drain() []*video.Frame { return nil }
func (d *av1FakeDec) Reset()                {}
func (d *av1FakeDec) Close()                {}

func av1Samples(t *testing.T) [][]byte {
	data, err := os.ReadFile("../av1/testdata/testsrc-64x64-8bit.ivf")
	if err != nil {
		t.Skip(err)
	}
	var out [][]byte
	for p := int(binary.LittleEndian.Uint16(data[6:])); p+12 <= len(data); {
		n := int(binary.LittleEndian.Uint32(data[p:]))
		p += 12
		if n > len(data)-p {
			break
		}
		out = append(out, data[p:p+n])
		p += n
	}
	if len(out) < 6 {
		t.Skip("clip too short")
	}
	return out
}

// TestAV1MidStreamFallback: a backend failure mid-stream switches the
// stream to the Go decoder at the next key frame.
func TestAV1MidStreamFallback(t *testing.T) {
	hw.ResetRegistry()
	defer hw.ResetRegistry()
	b := &av1Backend{failAt: 3}
	hw.Register(b)
	hw.SetFallback(media.CodecAV1, func(o video.Options) video.Decoder { return av1.New(o) })
	defer hw.SetFallback(media.CodecAV1, nil)
	samples := av1Samples(t)
	stream := append(append([][]byte(nil), samples[:5]...), samples...)
	d, err := hw.NewDecoder(media.CodecAV1, hw.DecoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	impl := func() string {
		name, _ := d.(video.ImplementationReporter).Implementation()
		return name
	}
	var errs []error
	got := 0
	for i, s := range stream {
		frames, err := d.Decode(media.Sample{Data: s})
		got += len(frames)
		for _, f := range frames {
			f.Release()
		}
		errs = append(errs, err)
		if i == 1 && impl() != "fakeav1" {
			t.Fatalf("sample 1 decoded by %q (%v)", impl(), err)
		}
	}
	if errs[2] == nil {
		t.Fatal("backend failure not reported")
	}
	for i := 3; i < 5; i++ {
		if !errors.Is(errs[i], video.ErrNeedKeyFrame) {
			t.Fatalf("sample %d: %v, want ErrNeedKeyFrame", i, errs[i])
		}
	}
	for i := 5; i < len(stream); i++ {
		if errs[i] != nil {
			t.Fatalf("sample %d after the key frame: %v", i, errs[i])
		}
	}
	if impl() == "fakeav1" || impl() == "" {
		t.Fatalf("still decoded by %q after the failure", impl())
	}
	if b.opened != 1 {
		t.Fatalf("backend opened %d times, want 1", b.opened)
	}
	if b.tiles == 0 {
		t.Fatal("no tiles reached the backend")
	}
	if got < len(samples) {
		t.Fatalf("only %d frames out", got)
	}
}

// TestAV1HeadersReachBackend: every sample of a clip reaches the backend
// with its parsed headers and tiles, and every shown frame comes out.
func TestAV1HeadersReachBackend(t *testing.T) {
	hw.ResetRegistry()
	defer hw.ResetRegistry()
	b := &av1Backend{}
	hw.Register(b)
	samples := av1Samples(t)
	d, err := hw.NewDecoder(media.CodecAV1, hw.DecoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	got := 0
	for i, s := range samples {
		frames, err := d.Decode(media.Sample{Data: s})
		if err != nil {
			t.Fatalf("sample %d: %v", i, err)
		}
		got += len(frames)
		for _, f := range frames {
			f.Release()
		}
	}
	if got != len(samples) || b.calls != len(samples) {
		t.Fatalf("%d frames, %d calls for %d samples", got, b.calls, len(samples))
	}
}
