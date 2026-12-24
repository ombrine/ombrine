package webapi

import "testing"

// TestCredSignalHookedOnce: a page reusing one AbortSignal for many
// ceremonies adds one abort algorithm to it, not one per call, and an
// abort reaches only the ceremony currently using the signal.
func TestCredSignalHookedOnce(t *testing.T) {
	st := &credState{}
	sig := &AbortSignal{}
	aborted := 0
	for i := 0; i < 1000; i++ {
		st.watchSignal(sig, func() { aborted++ })
		st.abortSig, st.abortCur = nil, nil // the ceremony settled
	}
	if n := len(sig.algorithms); n != 1 {
		t.Fatalf("%d algorithms on a reused signal", n)
	}
	sig.algorithms[0]()
	if aborted != 0 {
		t.Fatal("a settled ceremony was aborted")
	}
	cur := 0
	st.watchSignal(sig, func() { cur++ })
	sig.algorithms[0]()
	if cur != 1 || aborted != 0 {
		t.Fatalf("current %d, settled %d", cur, aborted)
	}
	for i := 0; i < 3*maxHookedSignals; i++ {
		st.watchSignal(&AbortSignal{}, func() {})
	}
	if len(st.hooked) > maxHookedSignals {
		t.Fatalf("%d signals remembered", len(st.hooked))
	}
}
