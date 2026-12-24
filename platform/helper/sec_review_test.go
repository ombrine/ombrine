package helper

import (
	"testing"
)

// TestSeccompHardening verifies that after LockDown:
//   - PR_SET_PDEATHSIG is denied (a compromised helper cannot clear its parent-death SIGKILL);
//   - prlimit64 and sched_setaffinity are allowed only for pid 0 or the helper's own PID,
//     not arbitrary host PIDs (preventing cross-process DoS in ModeLandlockOnly).
func TestSeccompHardening(t *testing.T) {
	const pid = 4242
	const otherPID = 9999
	for _, a := range []*Arch{archAMD64, archARM64} {
		p, err := BuildSeccomp(a, SeccompOptions{PID: pid})
		if err != nil {
			t.Fatal(err)
		}
		nr := func(name string) uint32 {
			v, ok := a.Nr(name)
			if !ok {
				t.Fatalf("%s: missing %s", a.Name, name)
			}
			return v
		}
		cases := []struct {
			name string
			args []uint64
			want uint32
		}{
			{"prctl", []uint64{1, 0}, errno(errEPERM)}, // PR_SET_PDEATHSIG must be denied after LockDown
			{"prlimit64", []uint64{0, 7, 0, 0}, RetAllow},
			{"prlimit64", []uint64{pid, 7, 0, 0}, RetAllow},
			{"prlimit64", []uint64{otherPID, 0, 0, 0}, errno(errEPERM)},
			{"prlimit64", []uint64{1<<32 | pid, 0, 0, 0}, errno(errEPERM)},
			{"sched_setaffinity", []uint64{0, 8, 0}, RetAllow},
			{"sched_setaffinity", []uint64{pid, 8, 0}, RetAllow},
			{"sched_setaffinity", []uint64{otherPID, 8, 0}, errno(errEPERM)},
			{"sched_setaffinity", []uint64{1<<32 | pid, 8, 0}, errno(errEPERM)},
		}
		for _, tc := range cases {
			got := evalBPF(t, p, nr(tc.name), a.Audit, tc.args...)
			if got != tc.want {
				t.Errorf("%s %s(%v): got %#x, want %#x", a.Name, tc.name, tc.args, got, tc.want)
			}
		}
	}
}
