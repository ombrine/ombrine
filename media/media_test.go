package media

import "testing"

func TestRTPCodecConstants(t *testing.T) {
	cases := []struct {
		got, want string
	}{
		{CodecPCMU, "pcmu"},
		{CodecPCMA, "pcma"},
		{CodecG722, "g722"},
		{CodecCN, "cn"},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
}
