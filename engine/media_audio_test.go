package engine

import (
	"sync"
	"testing"
	"time"

	"browser/platform"
	"browser/platform/headless"
)

func TestPageAudioAudibleAndMute(t *testing.T) {
	var mu sync.Mutex
	var reports []bool
	p := &Page{}
	p.cfg.OnAudible = func(on bool) { mu.Lock(); reports = append(reports, on); mu.Unlock() }
	hs, err := headless.NewAudioStream(platform.AudioConfig{SampleRate: 8000, Channels: 1})
	if err != nil {
		t.Fatal(err)
	}
	s := p.wrapAudio(hs).(*pageStream)
	defer s.Close()
	if _, err := s.Write(make([]float32, 80)); err != nil {
		t.Fatal(err)
	}
	if p.Audible() {
		t.Fatal("silence reported audible")
	}
	loud := make([]float32, 80)
	for i := range loud {
		loud[i] = 0.5
	}
	p.SetAudioMuted(true)
	if _, err := s.Write(loud); err != nil {
		t.Fatal(err)
	}
	if !p.Audible() {
		t.Fatal("sound while muted not reported audible")
	}
	if loud[0] != 0.5 {
		t.Fatal("mute modified the caller's samples")
	}
	deadline := time.Now().Add(5 * time.Second)
	for p.Audible() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if p.Audible() {
		t.Fatal("still audible after the hold-off")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reports) != 2 || !reports[0] || reports[1] {
		t.Fatalf("reports %v", reports)
	}
}
