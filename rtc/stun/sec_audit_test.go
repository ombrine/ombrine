package stun

import (
	"encoding/binary"
	"testing"
)

// TestSecMarshalLengthNoWrap verifies that MarshalWith never writes a wrapped
// 16-bit STUN header length that disagrees with the actual marshaled length.
func TestSecMarshalLengthNoWrap(t *testing.T) {
	m := &Message{Type: BindingRequest}
	m.Add(AttrData, make([]byte, 40000))
	m.Add(AttrSoftware, make([]byte, 30000))

	raw := m.Marshal(nil, []byte("secret-key"), true)
	if len(raw) < HeaderSize {
		t.Fatalf("short message: %d", len(raw))
	}
	hdrLen := int(binary.BigEndian.Uint16(raw[2:4]))
	if HeaderSize+hdrLen != len(raw) {
		t.Fatalf("STUN length field wrapped: header says %d body bytes (%d total), actual len=%d",
			hdrLen, HeaderSize+hdrLen, len(raw))
	}
	if _, err := Parse(raw); err != nil {
		t.Fatalf("marshaled STUN message is not parseable: %v", err)
	}
}

// TestSecPasswordAlgorithmsBounded verifies that PasswordAlgorithms rejects
// oversized or trailing-garbage PASSWORD-ALGORITHMS attributes.
func TestSecPasswordAlgorithmsBounded(t *testing.T) {
	// 16 valid MD5 entries followed by 60 KiB of trailing garbage.
	val := make([]byte, 16*4+60000)
	for i := 0; i < 16; i++ {
		binary.BigEndian.PutUint16(val[i*4:], PasswordAlgMD5)
		binary.BigEndian.PutUint16(val[i*4+2:], 0)
	}
	m := &Message{Type: NewType(MethodAllocate, ClassError)}
	m.Add(AttrPasswordAlgorithms, val)
	if algs, ok := m.PasswordAlgorithms(); ok {
		t.Fatalf("PasswordAlgorithms accepted oversized/trailing-garbage 60 KiB attribute (%d algs)", len(algs))
	}
}
