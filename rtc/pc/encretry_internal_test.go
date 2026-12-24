package pc

import (
	"testing"
	"time"
)

func TestEncRetrySchedule(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	var r encRetry
	if !r.due(t0) {
		t.Fatal("not due before any failure")
	}
	now := t0
	for i, want := range []time.Duration{1, 2, 4, 8, 8, 8} {
		if !r.fail(now, false) {
			t.Fatalf("gave up at failure %d", i+1)
		}
		w := want * time.Second
		if r.due(now.Add(w-time.Millisecond)) || !r.due(now.Add(w)) {
			t.Fatalf("failure %d: next attempt not after %v", i+1, w)
		}
		now = now.Add(w)
	}
	if !r.fail(now, false) || !r.soft || !r.due(now) {
		t.Fatalf("after the last retry: soft %v due %v, want an immediate software attempt", r.soft, r.due(now))
	}
	if r.fail(now, true) {
		t.Fatal("software fallback failure did not give up")
	}
}

func TestEncRetryResetOnSuccess(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	var r encRetry
	r.fail(t0, false)
	r.fail(t0.Add(time.Second), false)
	r.ok()
	if !r.due(t0.Add(time.Second)) {
		t.Fatal("not due after a success")
	}
	r.fail(t0.Add(10*time.Second), false)
	if r.due(t0.Add(10*time.Second+999*time.Millisecond)) || !r.due(t0.Add(11*time.Second)) {
		t.Fatal("backoff not restarted at 1 s after a success")
	}
}

// Under the per-site policy (pure-Go encoders only) a failure is final.
func TestEncRetryPolicyNoPlatform(t *testing.T) {
	var r encRetry
	if r.fail(time.Unix(0, 0), true) {
		t.Fatal("NoPlatform failure retried")
	}
}
