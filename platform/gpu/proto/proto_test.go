package proto

import (
	"testing"
)

func TestSpecsComplete(t *testing.T) {
	for op := Op(0); op < NumOps; op++ {
		s := Specs[op]
		if s.Name == "" {
			t.Errorf("op %d has no spec", op)
		}
		if s.Min < 0 || s.Max < s.Min || s.Max > maxArgsPerCommand {
			t.Errorf("op %s: bad arg range %d..%d", s.Name, s.Min, s.Max)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	var e Encoder
	e.Op(OpContext, 7)
	e.Op(OpViewport, 0, 0, 640, 480)
	e.Op(OpClearColor, F(0.25), F(0.5), F(1), F(1))
	e.Op(OpDrawBuffers, 2, 0x8CE0, 0x8CE1)
	e.Op(OpUniformWords, 0, 1, 1, 2, 3, 4)
	e.Op(OpReply, 42)
	msg := e.AppendBytes(nil)
	var d Decoder
	if err := d.Reset(msg); err != nil {
		t.Fatal(err)
	}
	want := []Op{OpContext, OpViewport, OpClearColor, OpDrawBuffers, OpUniformWords, OpReply}
	for i, w := range want {
		op, args, ok, err := d.Next()
		if !ok || err != nil || op != w {
			t.Fatalf("cmd %d: got %v ok=%v err=%v, want %v", i, op, ok, err, w)
		}
		if op == OpClearColor && AsF(args[1]) != 0.5 {
			t.Errorf("float arg = %v", AsF(args[1]))
		}
		if op == OpUniformWords && len(args) != 6 {
			t.Errorf("uniform words len %d", len(args))
		}
	}
	if _, _, ok, err := d.Next(); ok || err != nil {
		t.Fatalf("expected end, ok=%v err=%v", ok, err)
	}
}

func TestEncoderRejectsBadCount(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic for wrong argument count")
		}
	}()
	var e Encoder
	e.Op(OpViewport, 1, 2)
}

func TestDecoderMalformed(t *testing.T) {
	var d Decoder
	if d.Reset([]byte{1, 2, 3}) == nil {
		t.Error("odd length accepted")
	}
	if d.Reset(make([]byte, MaxMessage+4)) == nil {
		t.Error("oversized message accepted")
	}
	// truncated: header claims 4 args, only 1 present
	msg := []byte{4, 0, byte(OpViewport), 0, 1, 0, 0, 0}
	if err := d.Reset(msg); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := d.Next(); ok || err != ErrMalformed {
		t.Errorf("truncated: ok=%v err=%v", ok, err)
	}
	// unknown op
	msg = []byte{0, 0, 0xFF, 0x7F}
	d.Reset(msg)
	if _, _, ok, err := d.Next(); ok || err != ErrMalformed {
		t.Errorf("unknown op: ok=%v err=%v", ok, err)
	}
}

func TestReplyRoundTrip(t *testing.T) {
	r := Reply{Token: 9, Status: StatusGLError, FailedOp: OpDrawArrays, GLError: 0x505, Reset: ResetGuilty, HelperNS: 1<<33 + 5, Results: []uint32{1, 77}}
	msg := AppendReply(nil, &r)
	var got Reply
	if err := ParseReply(msg, &got); err != nil {
		t.Fatal(err)
	}
	if got.Token != 9 || got.Status != StatusGLError || got.FailedOp != OpDrawArrays || got.GLError != 0x505 ||
		got.Reset != ResetGuilty || got.HelperNS != r.HelperNS || len(got.Results) != 2 || got.Results[1] != 77 {
		t.Fatalf("got %+v", got)
	}
	if ParseReply(msg[:len(msg)-4], &got) == nil {
		t.Error("truncated reply accepted")
	}
}

func TestRefValid(t *testing.T) {
	if !(Ref{10, 5}).Valid(0, 15) || (Ref{10, 6}).Valid(0, 15) || (Ref{0xFFFFFFFF, 2}).Valid(0, 0xFFFFFFFF) {
		t.Error("Ref.Valid")
	}
	if (Ref{5, 1}).Valid(10, 10) {
		t.Error("below base accepted")
	}
}

func FuzzDecoder(f *testing.F) {
	var e Encoder
	e.Op(OpContext, 1)
	e.Op(OpDrawArrays, 4, 0, 3, 1)
	f.Add(e.AppendBytes(nil))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, msg []byte) {
		var d Decoder
		if d.Reset(msg) != nil {
			return
		}
		for i := 0; i < MaxMessage; i++ {
			op, args, ok, err := d.Next()
			if !ok || err != nil {
				return
			}
			if len(args) < Specs[op].Min || len(args) > Specs[op].Max {
				t.Fatalf("decoder returned %v with %d args", op, len(args))
			}
		}
	})
}

func FuzzParseReply(f *testing.F) {
	f.Add(AppendReply(nil, &Reply{Token: 1, Results: []uint32{1}}))
	f.Fuzz(func(t *testing.T, msg []byte) {
		var r Reply
		_ = ParseReply(msg, &r)
	})
}
