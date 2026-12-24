package js

import "testing"

// TestJoinAgentSymbols: the Runtimes of one agent share the global symbol
// registry (Symbol.for), also for keys registered before they joined.
func TestJoinAgentSymbols(t *testing.T) {
	a, b, c := New(), New(), New()
	sa, _ := a.RunScript("t", `Symbol.for('early')`)
	sb0, _ := b.RunScript("t", `Symbol.for('early')`)
	if sa.sym() == sb0.sym() {
		t.Fatal("separate agents share a symbol")
	}
	sc, _ := c.RunScript("t", `Symbol.for('c')`)
	c.JoinAgent(b) // c and b first, then that agent joins a's
	b.JoinAgent(a)
	if !a.SameAgent(c) || !b.SameAgent(a) {
		t.Fatal("not one agent")
	}
	for _, rt := range []*Runtime{a, b, c} {
		v, err := rt.RunScript("t", `Symbol.for('early')`)
		if err != nil || v.sym() != sa.sym() {
			t.Fatalf("Symbol.for('early') differs after the join (%v)", err)
		}
		v, _ = rt.RunScript("t", `Symbol.for('c')`)
		if v.sym() != sc.sym() {
			t.Fatal("Symbol.for('c') differs after the join")
		}
	}
	x, _ := a.RunScript("t", `Symbol.for('late')`)
	y, _ := c.RunScript("t", `Symbol.for('late')`)
	if x.sym() != y.sym() {
		t.Fatal("Symbol.for('late') differs")
	}
	if v, _ := b.RunScript("t", `Symbol.keyFor(Symbol.for('late'))`); b.ToGoString(v) != "late" {
		t.Fatalf("keyFor = %q", b.ToGoString(v))
	}
}

// TestRunJobsBefore: jobs of the Runtimes of one agent are numbered in the
// order they were queued, so a host can drain the queues in that order.
func TestRunJobsBefore(t *testing.T) {
	a, b := New(), New()
	b.JoinAgent(a)
	var log []string
	note := func(s string) func() { return func() { log = append(log, s) } }
	a.EnqueueJob(note("a1"))
	b.EnqueueJob(note("b1"))
	a.EnqueueJob(func() {
		log = append(log, "a2")
		a.EnqueueJob(note("a3")) // queued after b2
	})
	b.EnqueueJob(note("b2"))
	rts := []*Runtime{a, b}
	for round := 0; round < 100; round++ {
		best, second := -1, ^uint64(0)
		var bestSeq uint64
		for i, rt := range rts {
			s, ok := rt.NextJobSeq()
			if !ok {
				continue
			}
			if best < 0 || s < bestSeq {
				if best >= 0 {
					second = bestSeq
				}
				best, bestSeq = i, s
			} else if s < second {
				second = s
			}
		}
		if best < 0 {
			break
		}
		if err := rts[best].RunJobsBefore(second); err != nil {
			t.Fatal(err)
		}
	}
	got := ""
	for _, s := range log {
		got += s + " "
	}
	if got != "a1 b1 a2 b2 a3 " {
		t.Fatalf("order %q", got)
	}
	if a.PendingJobs() || b.PendingJobs() {
		t.Fatal("jobs left")
	}
	// a Runtime alone drains everything
	a.EnqueueJob(note("x"))
	a.EnqueueJob(note("y"))
	if err := a.RunJobsErr(); err != nil || len(log) != 7 {
		t.Fatalf("RunJobsErr: %v, %d jobs ran", err, len(log))
	}
}
