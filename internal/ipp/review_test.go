package ipp_test

import (
	"encoding/binary"
	"testing"

	"browser/internal/ipp"
)

// A collection member needs at least one value (RFC 8010 3.1.6): Decode
// rejects what Encode could not write back.
func TestReviewIPPEmptyCollectionMember(t *testing.T) {
	// IPP message with begCollection -> memberAttrName("foo") -> endCollection (no value for "foo"!)
	var b []byte
	b = append(b, 1, 1, 0, 0, 0, 0, 0, 1) // version 1.1, status 0, reqID 1
	b = append(b, byte(ipp.TagOperationGroup))
	tlv := func(tag ipp.Tag, name string, val []byte) {
		b = append(b, byte(tag))
		b = binary.BigEndian.AppendUint16(b, uint16(len(name)))
		b = append(b, name...)
		b = binary.BigEndian.AppendUint16(b, uint16(len(val)))
		b = append(b, val...)
	}
	tlv(ipp.TagBeginCollection, "media-col", nil)
	tlv(ipp.TagMemberName, "", []byte("empty-member"))
	tlv(ipp.TagEndCollection, "", nil)
	b = append(b, byte(ipp.TagEnd))

	if _, err := ipp.Decode(b); err == nil {
		t.Errorf("Decode accepted a valueless collection member")
	}
}
