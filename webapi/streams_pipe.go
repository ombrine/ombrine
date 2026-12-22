package webapi

// ReadableStreamPipeTo (Streams Standard §4.9.4), structured like the
// reference implementation.

import (
	"browser/js"
)

type pipeOptions struct {
	preventAbort, preventCancel, preventClose bool
	signal                                    *AbortSignal
}

// readPipeOptions converts a StreamPipeOptions dictionary (members in
// lexicographic order).
func (st *streamsRT) readPipeOptions(v js.Value) (pipeOptions, error) {
	var o pipeOptions
	d, err := st.dictObject(v, "StreamPipeOptions")
	if err != nil || d == nil {
		return o, err
	}
	b := func(key string, dst *bool) error {
		x, err := st.get(d, key)
		if err != nil {
			return err
		}
		*dst = st.rt.ToBoolean(x)
		return nil
	}
	if err := b("preventAbort", &o.preventAbort); err != nil {
		return o, err
	}
	if err := b("preventCancel", &o.preventCancel); err != nil {
		return o, err
	}
	if err := b("preventClose", &o.preventClose); err != nil {
		return o, err
	}
	sv, err := st.get(d, "signal")
	if err != nil {
		return o, err
	}
	if !sv.IsUndefined() {
		sig, ok := hostOf[*AbortSignal](sv)
		if !ok {
			return o, TypeErr("Failed to read the 'signal' property from 'StreamPipeOptions': Failed to convert value to 'AbortSignal'.")
		}
		o.signal = sig
	}
	return o, nil
}

// waitForAll implements "getting a promise to wait for all".
func (st *streamsRT) waitForAll(ps []*js.Object) *js.Object {
	d := st.newDeferred()
	if len(ps) == 0 {
		// settles two reactions later, as Chromium's empty Promise.all
		d.resolve(st.resolved(js.Undefined).Value())
		return d.p
	}
	left := len(ps)
	rejected := false
	for _, p := range ps {
		st.upon(p, func(js.Value) {
			left--
			if left == 0 && !rejected {
				d.resolve(js.Undefined)
			}
		}, func(e js.Value) {
			if !rejected {
				rejected = true
				d.reject(e)
			}
		})
	}
	return d.p
}

// pipeTo implements ReadableStreamPipeTo.
func (st *streamsRT) pipeTo(source *readableStream, dest *writableStream, opt pipeOptions) *js.Object {
	reader, err := st.acquireDefaultReader(source)
	st.must(err)
	writer, err := st.acquireWriter(dest)
	st.must(err)
	source.disturbed = true
	shuttingDown := false
	finished := false
	var lastWrite *js.Object // the promise of the last write (nil: none yet)
	result := st.newDeferred()

	finalize := func(isError bool, e js.Value) {
		if finished {
			return
		}
		finished = true
		st.writerRelease(writer)
		st.defaultReaderRelease(reader)
		if isError {
			result.reject(e)
		} else {
			result.resolve(js.Undefined)
		}
	}
	// waitForWrites settles after the last write did (Chromium's timing)
	waitForWrites := func() *js.Object {
		if lastWrite == nil {
			return st.resolved(js.Undefined)
		}
		return st.then(lastWrite, nil, func(js.Value) (js.Value, error) { return js.Undefined, nil })
	}
	// derived: the shutdown actions settle one reaction after the
	// promise they wrap, as in Chromium
	derived := func(p *js.Object) *js.Object { return st.then(p, nil, nil) }
	isReading := false
	shutdownWithAction := func(action func() *js.Object, originalIsError bool, originalError js.Value) {
		if shuttingDown {
			return
		}
		shuttingDown = true
		doTheRest := func() {
			st.upon(action(), func(js.Value) { finalize(originalIsError, originalError) },
				func(e js.Value) { finalize(true, e) })
		}
		// wait until every chunk that has been read has been written
		if dest.state == wstWritable && !dest.closeQueuedOrInFlight() {
			st.upon(waitForWrites(), func(js.Value) { doTheRest() }, func(js.Value) { doTheRest() })
		} else {
			doTheRest()
		}
	}
	shutdown := func(isError bool, e js.Value) {
		if shuttingDown {
			return
		}
		shuttingDown = true
		if dest.state == wstWritable && !dest.closeQueuedOrInFlight() {
			fin := func(js.Value) { finalize(isError, e) }
			st.upon(waitForWrites(), fin, fin)
		} else {
			finalize(isError, e)
		}
	}

	if sig := opt.signal; sig != nil {
		abortAlgorithm := func() {
			if finished {
				return
			}
			e := sig.Reason
			var actions []func() *js.Object
			if !opt.preventAbort {
				actions = append(actions, func() *js.Object {
					if dest.state == wstWritable {
						return derived(st.wsAbort(dest, e))
					}
					return st.resolved(js.Undefined)
				})
			}
			if !opt.preventCancel {
				actions = append(actions, func() *js.Object {
					if source.state == rsReadable {
						return derived(st.rsCancel(source, e))
					}
					return st.resolved(js.Undefined)
				})
			}
			shutdownWithAction(func() *js.Object {
				ps := make([]*js.Object, 0, len(actions))
				for _, a := range actions {
					ps = append(ps, a())
				}
				return st.waitForAll(ps)
			}, true, e)
		}
		if sig.Aborted {
			abortAlgorithm()
			return result.p
		}
		sig.AddAlgorithm(abortAlgorithm)
	}

	// errors must be propagated forward (a pending read's error steps
	// see the error first)
	errorForward := func(e js.Value) {
		if !opt.preventAbort {
			shutdownWithAction(func() *js.Object { return derived(st.wsAbort(dest, e)) }, true, e)
		} else {
			shutdown(true, e)
		}
	}
	if source.state == rsErrored {
		errorForward(source.storedError)
	} else {
		st.upon(reader.closed.p, nil, errorForward)
	}
	// errors must be propagated backward
	if dest.state == wstErrored {
		e := dest.storedError
		if !opt.preventCancel {
			shutdownWithAction(func() *js.Object { return st.rsCancel(source, e) }, true, e)
		} else {
			shutdown(true, e)
		}
	} else {
		st.upon(writer.closed.p, nil, func(e js.Value) {
			if !opt.preventCancel {
				shutdownWithAction(func() *js.Object { return st.rsCancel(source, e) }, true, e)
			} else {
				shutdown(true, e)
			}
		})
	}
	closeForward := func() {
		if !opt.preventClose {
			shutdownWithAction(func() *js.Object { return derived(st.writerCloseWithErrorPropagation(writer)) }, false, js.Undefined)
		} else {
			shutdown(false, js.Undefined)
		}
	}
	// closing must be propagated forward
	if source.state == rsClosed {
		closeForward()
	} else {
		st.upon(reader.closed.p, func(js.Value) {
			if isReading {
				return // the read's close steps (or the pending chunk) handle it
			}
			closeForward()
		}, nil)
	}
	// closing must be propagated backward
	if dest.closeQueuedOrInFlight() || dest.state == wstClosed {
		destClosed := st.typeError("the destination writable stream closed before all data could be piped to it")
		if !opt.preventCancel {
			shutdownWithAction(func() *js.Object { return st.rsCancel(source, destClosed) }, true, destClosed)
		} else {
			shutdown(true, destClosed)
		}
	}
	// the pipe loop (as in Chromium: read whenever the destination has
	// no backpressure, write each chunk from a microtask)
	var handleNextEvent func()
	handleNextEvent = func() {
		if shuttingDown {
			return
		}
		d, ok := st.writerDesiredSize(writer)
		if !ok {
			return // erroring: the closed handler cancels the pipe
		}
		if d <= 0 {
			st.upon(writer.ready.p, func(js.Value) { handleNextEvent() }, func(js.Value) {})
			return
		}
		isReading = true
		st.defaultReaderRead(reader, &readRequest{
			chunk: func(chunk js.Value) {
				st.microtask(func() {
					isReading = false
					if writer.stream == nil {
						return
					}
					lastWrite = st.writerWrite(writer, chunk)
					st.markHandled(lastWrite)
					handleNextEvent()
				})
			},
			close: func() {
				isReading = false
				closeForward()
			},
			err: func(e js.Value) {
				isReading = false
				errorForward(e)
			},
		})
	}
	handleNextEvent()
	return result.p
}
