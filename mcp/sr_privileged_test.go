package mcp

import (
	"context"
	"testing"
)

// TestSRPrivilegedReadResourceRateLimitAndSizePreCheck verifies that
// resources/read enforces the session rate limit and rejects oversized binary
// blobs before base64-encoding and marshaling them.
func TestSRPrivilegedReadResourceRateLimitAndSizePreCheck(t *testing.T) {
	// Rate limit check on resources/read.
	s := NewServer(Options{RatePerSecond: 0.01, RateBurst: 2})
	s.AddResource(Resource{URI: "test://small", Name: "small", Read: func(context.Context, *Session) ([]ResourceContents, error) {
		return []ResourceContents{{URI: "test://small", Text: "ok"}}, nil
	}})
	c, _ := stdioClient(t, s)
	ctx := ctxT(t)
	for i := 0; i < 2; i++ {
		if _, err := c.ReadResource(ctx, "test://small"); err != nil {
			t.Fatalf("call %d failed unexpectedly: %v", i, err)
		}
	}
	if _, err := c.ReadResource(ctx, "test://small"); err == nil {
		t.Fatal("resources/read exceeded RateBurst without rate limiting")
	}

	// Pre-marshal size check on oversized blob.
	s2 := NewServer(Options{MaxResultBytes: 1024})
	big := make([]byte, 2048)
	s2.AddResource(Resource{URI: "test://big", Name: "big", Read: func(context.Context, *Session) ([]ResourceContents, error) {
		return []ResourceContents{{URI: "test://big", Blob: big}}, nil
	}})
	c2, _ := stdioClient(t, s2)
	if _, err := c2.ReadResource(ctx, "test://big"); err == nil {
		t.Fatal("oversized blob resource succeeded")
	}
}
