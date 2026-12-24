package webgl

import "browser/platform/gpu/proto"

// Queries, sync objects and transform feedback objects (WebGL 2). Query
// results and fence signals become visible only after the current task
// returns to the event loop: they are queued and released by
// TaskBoundary, which the bindings call from a posted task (OnTaskWork).

// wantTask asks the bindings for a task boundary callback.
func (c *Context) wantTask() {
	if c.taskQueued || c.OnTaskWork == nil {
		return
	}
	c.taskQueued = true
	c.OnTaskWork()
}

// TaskBoundary makes ended queries available and signals fences created
// before the current task ended. The bindings call it from a task posted
// in response to OnTaskWork.
func (c *Context) TaskBoundary() {
	c.taskQueued = false
	if c.gpu != nil {
		c.gpu.taskBoundary()
	}
	for _, q := range c.pendingQ {
		if q.pending {
			q.pending = false
			q.available = true
		}
	}
	c.pendingQ = c.pendingQ[:0]
	for _, s := range c.pendingS {
		s.signaled = true
	}
	c.pendingS = c.pendingS[:0]
}

func (c *Context) querySlot(target uint32) **Query {
	switch target {
	case ANY_SAMPLES_PASSED, ANY_SAMPLES_PASSED_CONSERVATIVE:
		return &c.st.queryAny
	case TRANSFORM_FEEDBACK_PRIMITIVES_WRITTEN:
		return &c.st.queryTF
	}
	c.setError(INVALID_ENUM)
	return nil
}

// BeginQuery starts a query.
func (c *Context) BeginQuery(target uint32, q *Query) {
	if c.lost || !c.need2() {
		return
	}
	slot := c.querySlot(target)
	if slot == nil {
		return
	}
	if q == nil {
		c.setError(INVALID_OPERATION)
		return
	}
	if !c.checkObj(&q.object, INVALID_OPERATION) {
		return
	}
	if *slot != nil || q.active {
		c.setError(INVALID_OPERATION)
		return
	}
	if q.target != 0 && q.target != target {
		c.setError(INVALID_OPERATION)
		return
	}
	q.target = target
	q.active = true
	q.available = false
	q.pending = false
	q.result = 0
	*slot = q
	if c.gpu != nil {
		c.gpu.beginQuery(target, q)
	}
}

// EndQuery ends the active query of target; its result becomes available
// after the current task.
func (c *Context) EndQuery(target uint32) {
	if c.lost || !c.need2() {
		return
	}
	slot := c.querySlot(target)
	if slot == nil {
		return
	}
	q := *slot
	if q == nil || q.target != target && !(isAnySamples(q.target) && isAnySamples(target)) {
		c.setError(INVALID_OPERATION)
		return
	}
	q.active = false
	q.pending = true
	*slot = nil
	if c.gpu != nil {
		c.gpu.endQuery(q)
	}
	c.pendingQ = append(c.pendingQ, q)
	c.wantTask()
}

func isAnySamples(t uint32) bool {
	return t == ANY_SAMPLES_PASSED || t == ANY_SAMPLES_PASSED_CONSERVATIVE
}

// GetQuery returns the active query of target (pname CURRENT_QUERY).
func (c *Context) GetQuery(target, pname uint32) *Query {
	if c.lost || !c.need2() {
		return nil
	}
	slot := c.querySlot(target)
	if slot == nil {
		return nil
	}
	if pname != CURRENT_QUERY {
		c.setError(INVALID_ENUM)
		return nil
	}
	q := *slot
	if q == nil || q.target != target {
		return nil
	}
	return q
}

// GetQueryParameter returns QUERY_RESULT (uint32, or bool for the
// any-samples targets) or QUERY_RESULT_AVAILABLE (bool).
func (c *Context) GetQueryParameter(q *Query, pname uint32) any {
	if c.lost || !c.need2() || q == nil {
		return nil
	}
	if !c.checkObj(&q.object, INVALID_OPERATION) {
		return nil
	}
	if q.active || q.target == 0 {
		c.setError(INVALID_OPERATION)
		return nil
	}
	switch pname {
	case QUERY_RESULT_AVAILABLE:
		return q.available
	case QUERY_RESULT:
		r := q.result
		if !q.available {
			r = 0
		}
		if isAnySamples(q.target) && r != 0 {
			r = 1 // a GLuint 0 or 1, as the CTS expects (not a boolean)
		}
		return r
	}
	c.setError(INVALID_ENUM)
	return nil
}

// countSamples adds passed samples to the active occlusion query.
func (c *Context) countSamples(n int64) {
	if q := c.st.queryAny; q != nil && n > 0 {
		q.result = 1
	}
}

// ---------------------------------------------------------------------------
// Sync objects

// ClientWaitSync returns ALREADY_SIGNALED or TIMEOUT_EXPIRED (fences
// signal at the next task boundary; MAX_CLIENT_WAIT_TIMEOUT_WEBGL is 0).
func (c *Context) ClientWaitSync(s *Sync, flags uint32, timeout int64) uint32 {
	if c.lost || !c.need2() {
		return WAIT_FAILED
	}
	if s == nil || !c.checkObj(&s.object, INVALID_VALUE) {
		return WAIT_FAILED
	}
	if flags&^SYNC_FLUSH_COMMANDS_BIT != 0 {
		c.setError(INVALID_VALUE)
		return WAIT_FAILED
	}
	if timeout > maxClientWaitTimeout {
		c.setError(INVALID_OPERATION)
		return WAIT_FAILED
	}
	if s.signaled {
		return ALREADY_SIGNALED
	}
	return TIMEOUT_EXPIRED
}

// WaitSync validates its arguments (a no-op: rendering is synchronous).
func (c *Context) WaitSync(s *Sync, flags uint32, timeout int64) {
	if c.lost || !c.need2() {
		return
	}
	if s == nil || !c.checkObj(&s.object, INVALID_VALUE) {
		return
	}
	if flags != 0 || timeout != TIMEOUT_IGNORED {
		c.setError(INVALID_VALUE)
	}
}

// GetSyncParameter returns a sync parameter (uint32).
func (c *Context) GetSyncParameter(s *Sync, pname uint32) any {
	if c.lost || !c.need2() || s == nil {
		return nil
	}
	if !c.checkObj(&s.object, INVALID_VALUE) {
		return nil
	}
	switch pname {
	case OBJECT_TYPE:
		return uint32(SYNC_FENCE)
	case SYNC_STATUS:
		if s.signaled {
			return uint32(SIGNALED)
		}
		return uint32(UNSIGNALED)
	case SYNC_CONDITION:
		return uint32(SYNC_GPU_COMMANDS_COMPLETE)
	case SYNC_FLAGS:
		return uint32(0)
	}
	c.setError(INVALID_ENUM)
	return nil
}

// ---------------------------------------------------------------------------
// Transform feedback

// BindTransformFeedback binds a transform feedback object (nil: default).
func (c *Context) BindTransformFeedback(target uint32, t *TransformFeedback) {
	if c.lost || !c.need2() {
		return
	}
	if target != TRANSFORM_FEEDBACK {
		c.setError(INVALID_ENUM)
		return
	}
	if t != nil && !c.checkObj(&t.object, INVALID_OPERATION) {
		return
	}
	if c.st.tf.active && !c.st.tf.paused {
		c.setError(INVALID_OPERATION)
		return
	}
	if t == nil {
		t = c.st.defaultTF
	}
	t.bound = true
	c.st.tf = t
}

// tfOutputs returns how many buffers the program captures into.
func tfBufferCount(lp *linkedProgram, mode uint32) int {
	if lp == nil || len(lp.l.TF) == 0 {
		return 0
	}
	if mode == SEPARATE_ATTRIBS {
		return len(lp.l.TF)
	}
	return 1
}

// BeginTransformFeedback starts capturing vertex outputs.
func (c *Context) BeginTransformFeedback(mode uint32) {
	if c.lost || !c.need2() {
		return
	}
	if mode != POINTS && mode != LINES && mode != TRIANGLES {
		c.setError(INVALID_ENUM)
		return
	}
	tf := c.st.tf
	p := c.st.program
	if tf.active || p == nil || p.linked == nil {
		c.setError(INVALID_OPERATION)
		return
	}
	n := tfBufferCount(p.linked, p.tfMode)
	if n == 0 {
		c.setError(INVALID_OPERATION)
		return
	}
	for i := 0; i < n; i++ {
		if tf.buffers[i].buf == nil {
			c.setError(INVALID_OPERATION)
			return
		}
	}
	// WebGL 2: one buffer on two binding points (used or not)
	for i := range tf.buffers {
		for j := i + 1; j < len(tf.buffers); j++ {
			if b := tf.buffers[i].buf; b != nil && tf.buffers[j].buf == b {
				c.setError(INVALID_OPERATION)
				return
			}
		}
	}
	tf.active, tf.paused = true, false
	if c.tfActive == nil {
		c.tfActive = map[*TransformFeedback]struct{}{}
	}
	c.tfActive[tf] = struct{}{}
	tf.mode = mode
	tf.prog = p
	tf.progLink = p.linkCount
	tf.written = [maxTFBuffers]int64{}
	tf.primitives = 0
	if c.gpu != nil {
		c.gpu.beginTF(mode)
	}
}

// EndTransformFeedback stops capturing.
func (c *Context) EndTransformFeedback() {
	if c.lost || !c.need2() {
		return
	}
	tf := c.st.tf
	if !tf.active {
		c.setError(INVALID_OPERATION)
		return
	}
	tf.active, tf.paused = false, false
	delete(c.tfActive, tf)
	tf.prog = nil
	if c.gpu != nil {
		c.gpu.tfOp(proto.OpEndTransformFeedback)
	}
}

// PauseTransformFeedback pauses capturing.
func (c *Context) PauseTransformFeedback() {
	if c.lost || !c.need2() {
		return
	}
	tf := c.st.tf
	if !tf.active || tf.paused {
		c.setError(INVALID_OPERATION)
		return
	}
	tf.paused = true
	if c.gpu != nil {
		c.gpu.tfOp(proto.OpPauseTransformFeedback)
	}
}

// ResumeTransformFeedback resumes capturing.
func (c *Context) ResumeTransformFeedback() {
	if c.lost || !c.need2() {
		return
	}
	tf := c.st.tf
	if !tf.active || !tf.paused || c.st.program != tf.prog {
		c.setError(INVALID_OPERATION)
		return
	}
	tf.paused = false
	if c.gpu != nil {
		c.gpu.tfOp(proto.OpResumeTransformFeedback)
	}
}
