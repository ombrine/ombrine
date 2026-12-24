package hw_test

import (
	"encoding/binary"
	"errors"
	"os"
	"testing"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/vp9"
)

// vp9Backend is a fake hardware VP9 backend whose decoders fail at the
// failAt-th Decode call (0 = never) and otherwise output one gray frame
// per shown frame.
type vp9Backend struct {
	failAt  int
	calls   int
	opened  int
	headers int
}

func (b *vp9Backend) Name() string { return "fakevp9" }
func (b *vp9Backend) Probe() ([]hw.Capability, error) {
	return []hw.Capability{{Codec: media.CodecVP9, Accel: hw.AccelHardware, Profiles: []int{0}, MaxWidth: 4096, MaxHeight: 4096}}, nil
}
func (b *vp9Backend) NewDecoder(c hw.Capability, cfg hw.DecoderConfig) (hw.Decoder, error) {
	b.opened++
	return &vp9FakeDec{b: b}, nil
}
func (b *vp9Backend) NewEncoder(c hw.Capability) (video.Encoder, error) {
	return nil, video.ErrUnsupported
}

type vp9FakeDec struct{ b *vp9Backend }

func (d *vp9FakeDec) Decode(au *hw.AccessUnit) ([]*video.Frame, error) {
	d.b.calls++
	if d.b.failAt > 0 && d.b.calls == d.b.failAt {
		return nil, errors.New("fake driver failure")
	}
	var out []*video.Frame
	for _, f := range au.VP9 {
		d.b.headers++
		if f.Header == nil || len(f.Data) != f.Header.Size {
			return nil, errors.New("frame without header")
		}
		if f.Header.ShowFrame || f.Header.ShowExisting {
			fr, err := hw.NewFrame(f.Header.Width, f.Header.Height, au.PTS)
			if err != nil {
				return out, err
			}
			out = append(out, fr)
		}
	}
	return out, nil
}
func (d *vp9FakeDec) Drain() []*video.Frame { return nil }
func (d *vp9FakeDec) Reset()                {}
func (d *vp9FakeDec) Close()                {}

func vp9Samples(t *testing.T) [][]byte {
	data, err := os.ReadFile("../vp9/testdata/tiny-420.ivf")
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

// TestVP9MidStreamFallback: a backend failure mid-stream switches the
// stream to the Go decoder at the next key frame; frames in between are
// refused with ErrNeedKeyFrame.
func TestVP9MidStreamFallback(t *testing.T) {
	hw.ResetRegistry()
	defer hw.ResetRegistry()
	b := &vp9Backend{failAt: 3}
	hw.Register(b)
	hw.SetFallback(media.CodecVP9, func(o video.Options) video.Decoder { return vp9.New(o) })
	defer hw.SetFallback(media.CodecVP9, nil)
	samples := vp9Samples(t)
	// The clip again after its end: its first sample is a key frame.
	stream := append(append([][]byte(nil), samples[:5]...), samples...)
	d, err := hw.NewDecoder(media.CodecVP9, hw.DecoderOptions{})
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
		if i == 1 && impl() != "fakevp9" {
			t.Fatalf("sample 1 decoded by %q", impl())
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
	if impl() == "fakevp9" || impl() == "" {
		t.Fatalf("still decoded by %q after the failure", impl())
	}
	if b.opened != 1 {
		t.Fatalf("backend opened %d times, want 1 (failed backends are not retried)", b.opened)
	}
	if got < len(samples) {
		t.Fatalf("only %d frames out", got)
	}
}

// TestVP9PolicyGoDecoder: with hardware turned off, NewDecoder hands out
// the Go decoder itself.
func TestVP9PolicyGoDecoder(t *testing.T) {
	hw.ResetRegistry()
	defer hw.ResetRegistry()
	hw.Register(&vp9Backend{})
	hw.SetFallback(media.CodecVP9, func(o video.Options) video.Decoder { return vp9.New(o) })
	defer hw.SetFallback(media.CodecVP9, nil)
	hw.SetPolicy(hw.Policy{DisableHardware: true})
	d, err := hw.NewDecoder(media.CodecVP9, hw.DecoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, ok := d.(*vp9.Decoder); !ok {
		t.Fatalf("got %T, want the Go decoder", d)
	}
}

// TestVP9HeadersReachBackend: every frame reaches the backend with its
// parsed header, hidden frames of superframes included.
func TestVP9HeadersReachBackend(t *testing.T) {
	hw.ResetRegistry()
	defer hw.ResetRegistry()
	b := &vp9Backend{}
	hw.Register(b)
	samples := vp9Samples(t)
	d, err := hw.NewDecoder(media.CodecVP9, hw.DecoderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	nframes := 0
	for i, s := range samples {
		fr, err := vp9.Frames(nil, s)
		if err != nil {
			t.Fatal(err)
		}
		nframes += len(fr)
		frames, err := d.Decode(media.Sample{Data: s})
		if err != nil {
			t.Fatalf("sample %d: %v", i, err)
		}
		for _, f := range frames {
			f.Release()
		}
	}
	if b.headers != nframes {
		t.Fatalf("backend saw %d frames, want %d", b.headers, nframes)
	}
}
