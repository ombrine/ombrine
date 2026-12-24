package js

// An agent is the state that the Runtimes of one ECMAScript agent share:
// the realms of same origin-domain windows that can reach each other
// synchronously each have their own Runtime here, but one global symbol
// registry (Symbol.for gives every realm the same symbol) and one order of
// promise jobs (HostEnqueuePromiseJob is first in, first out per agent).
// A Runtime starts with an agent of its own; JoinAgent merges two.
//
// The Runtimes of an agent must run on one goroutine.
type agent struct {
	fwd     *agent // set once this agent was merged into another
	symbols map[string]*Symbol
	jobSeq  uint64 // sequence number of the last job queued
}

func newAgent() *agent { return &agent{symbols: map[string]*Symbol{}} }

// ag returns rt's agent.
func (rt *Runtime) ag() *agent {
	a := rt.agent
	if a.fwd == nil {
		return a
	}
	for a.fwd != nil {
		a = a.fwd
	}
	rt.agent = a
	return a
}

// JoinAgent puts rt and every Runtime of its agent into other's agent:
// they share its symbol registry (a key registered on both sides keeps
// other's symbol) and one order of jobs from now on (RunJobsBefore).
func (rt *Runtime) JoinAgent(other *Runtime) {
	ra, oa := rt.ag(), other.ag()
	if ra == oa {
		return
	}
	for k, s := range ra.symbols {
		if _, ok := oa.symbols[k]; !ok {
			oa.symbols[k] = s
		}
	}
	if ra.jobSeq > oa.jobSeq {
		oa.jobSeq = ra.jobSeq
	}
	ra.symbols = nil
	ra.fwd = oa
	rt.agent = oa
}

// SameAgent reports whether rt and other are in one agent (JoinAgent).
func (rt *Runtime) SameAgent(other *Runtime) bool { return rt.ag() == other.ag() }

// nextJobSeq numbers a job that is being queued.
func (rt *Runtime) nextJobSeq() uint64 {
	a := rt.ag()
	a.jobSeq++
	return a.jobSeq
}

// NextJobSeq returns the sequence number of rt's oldest queued job: jobs
// are numbered in the order in which the Runtimes of the agent queued
// them. ok is false when rt has no job queued.
func (rt *Runtime) NextJobSeq() (seq uint64, ok bool) {
	if rt.jobsHead < len(rt.jobs) {
		return rt.jobs[rt.jobsHead].seq, true
	}
	return 0, false
}

// RunJobsBefore is RunJobsErr for the jobs with a sequence number below
// limit: it returns when rt's oldest job is not one of them (or none is
// left). The host of an agent with several Runtimes drains their queues
// in one order with it: the Runtime with the oldest job runs until its
// next job is younger than the oldest job of the others. Unhandled
// rejections are not reported (RunJobsErr does, once the queues are
// empty).
func (rt *Runtime) RunJobsBefore(limit uint64) error { return rt.runJobs(limit, false) }
