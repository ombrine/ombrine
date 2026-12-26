package audiodevice

import (
	"sync"
	"testing"
	"time"
)

type delayRecordingProc struct {
	mu     sync.Mutex
	delays []time.Duration
}

func (p *delayRecordingProc) AnalyzeRender([]float32) {}
func (p *delayRecordingProc) ProcessCapture(_ []float32, d time.Duration) bool {
	p.mu.Lock()
	p.delays = append(p.delays, d)
	p.mu.Unlock()
	return true
}

// TestStreamDelayUsesLiveOutputLatency verifies that ProcessCapture receives
// input latency plus the live render Output.Latency() rather than a hardcoded
// 20 ms targetLatency.
func TestStreamDelayUsesLiveOutputLatency(t *testing.T) {
	out := newFakeOutput("")
	out.latency = 45 * time.Millisecond
	in := newFakeInput()
	proc := &delayRecordingProc{}

	e := New(Config{
		OpenOutput:   func(OutputConfig) (Output, error) { return out, nil },
		OpenInput:    func(InputConfig) (Input, error) { return in, nil },
		NewProcessor: func(ProcessorConfig) (Processor, error) { return proc, nil },
		Sleep:        func(time.Duration) {},
	})
	defer e.Close()

	// Start playout so renderLoop runs and samples out.Latency() = 45 ms.
	rm := e.AddPlayout(&constSource{v: 0.1})
	defer rm()
	<-out.frames
	<-out.frames

	src, err := e.OpenMicrophone("", MicOptions{EchoCancellation: true})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Stop()

	// Push one 10 ms frame into the microphone.
	in.frames <- make([]float32, frame10)
	// Wait until ProcessCapture has been called.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		proc.mu.Lock()
		n := len(proc.delays)
		var got time.Duration
		if n > 0 {
			got = proc.delays[0]
		}
		proc.mu.Unlock()
		if n > 0 {
			want := 10*time.Millisecond + 45*time.Millisecond
			if got != want {
				t.Fatalf("ProcessCapture streamDelay = %v, want %v (10ms input + 45ms live output)", got, want)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for ProcessCapture")
}
