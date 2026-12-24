package helper

import (
	"testing"

	"browser/platform/gpu/proto"
	phelper "browser/platform/helper"
)

func TestParseArgs(t *testing.T) {
	a := Args{Upload: 65536, Download: 4096}
	if g, err := ParseArgs(a.String(), false); err != nil || g != a {
		t.Fatalf("%+v %v", g, err)
	}
	full := Args{Upload: 1 << 20, Download: 1 << 20, Fake: true, AllowSW: true}
	if g, err := ParseArgs(full.String(), true); err != nil || g != full {
		t.Fatalf("round trip: %+v %v", g, err)
	}
	bad := []string{
		"",
		"up=65536",
		"up=65536,down=4096,up=65536",
		"up=65537,down=4096",
		"up=0,down=4096",
		"up=-4096,down=4096",
		"up=1073741824,down=1073741824",
		"up=65536,down=4096,fake=1", // test-only without test
		"up=65536,down=4096,sw=1",
		"up=65536,down=4096,x=1",
		"up=65536,down=4096,fake=1,sw=1,y=2",
		"up=65536;down=4096",
	}
	for _, b := range bad {
		if _, err := ParseArgs(b, false); err == nil {
			t.Errorf("accepted %q", b)
		}
	}
}

func TestSoftwareRenderer(t *testing.T) {
	if !softwareRenderer(&proto.Ready{GLRenderer: "llvmpipe (LLVM 19.1.7, 256 bits)"}) {
		t.Error("llvmpipe accepted")
	}
	if softwareRenderer(&proto.Ready{GLRenderer: "NVIDIA GeForce RTX 5060 Ti/PCIe/SSE2"}) {
		t.Error("NVIDIA refused")
	}
}

// The ready envelope of platform/helper is the GPU protocol's handshake.
func TestReadyMagic(t *testing.T) {
	if phelper.ReadyMagic != proto.ReplyReady || phelper.MaxReady != proto.MaxReply || phelper.MaxShm != proto.MaxSharedMemory {
		t.Error("platform/helper and platform/gpu/proto disagree")
	}
}

// IsHelperInvocation is false for the test binary itself.
func TestNotHelper(t *testing.T) {
	if IsHelperInvocation() {
		t.Fatal("test binary detected as a helper")
	}
}
