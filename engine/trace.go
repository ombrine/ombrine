package engine

// Tracer receives the spans of a page's work for performance tooling
// (cmd/perfbench). Set Config.Tracer; with nil (the default) each span
// costs one nil check.
//
// Spans are named after the safely() labels that already bracket the
// pipeline's phases: "task <source>" (one event-loop task), "timers",
// "microtasks", "render" (a full rendering step), "style", "restyle",
// "layout", "paint" (inside "render", only when frames are delivered),
// "rendering observers", "parser", "script", "dispatch <type>",
// "image decode", "font", "svg raster", "snapshot", and "event loop", which
// brackets a whole loop iteration including the idle wait (consumers
// should treat it as a container, not as work).
type Tracer interface {
	// LoopStart is called once on the page's event-loop goroutine before
	// it runs anything (a profiler may lock the goroutine to its thread
	// here to read the thread's CPU time).
	LoopStart()
	// Begin and End bracket a span; pairs nest properly per goroutine.
	// Most spans run on the event-loop goroutine, but some ("image
	// decode", "font", "svg raster") can also run on worker goroutines:
	// implementations must be goroutine-safe.
	Begin(span string)
	End(span string)
}
