package pipeline

import (
	"testing"
	"time"

	"browser/media/codec/video"
)

// FuzzLiveSource drives a Live with an arbitrary sequence of frames
// (sizes, strides, display sizes), audio chunks (rates, channel counts,
// lengths) and control calls: no panics, the audio queue stays bounded
// and pushes never block.
func FuzzLiveSource(f *testing.F) {
	f.Add([]byte{0, 10, 10, 1, 2, 48, 0, 3, 4, 5})
	f.Add([]byte{1, 255, 1, 1, 7, 2, 0, 0, 6, 1, 1, 200, 3, 9})
	f.Add([]byte{2, 0, 0, 2, 0, 0, 0, 7, 7, 7, 8})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4096 {
			return
		}
		out := &captureOut{}
		clock := time.Unix(1000, 0)
		l := NewLive(LiveConfig{Now: func() time.Time { return clock }, Notify: func() {},
			OpenAudio: func(int, int) (AudioStream, error) { return out, nil }})
		defer l.Close()
		var ins []*LiveAudioIn
		next := func() int {
			if len(data) == 0 {
				return 0
			}
			b := int(data[0])
			data = data[1:]
			return b
		}
		for len(data) > 0 {
			switch next() % 10 {
			case 0: // frame
				// at most 64K pixels: big frames only make runs slow
				w, h := next()+next()%8, next()+next()%8
				fr := &video.Frame{Width: w, Height: h} // no planes
				if w > 0 && h > 0 && next()%4 != 0 {
					fr = video.NewI420(w, h)
					if next()%2 == 1 {
						fr.DisplayWidth, fr.DisplayHeight = next()*4, next()*4
					}
				}
				l.PushVideo(fr, clock)
			case 1: // audio chunk
				if len(ins) == 0 {
					continue
				}
				in := ins[next()%len(ins)]
				rates := []int{8000, 16000, 22050, 44100, 48000, 96000, 1, 0, -5, 384001}
				rate := rates[next()%len(rates)]
				ch := next() % 9
				n := next() * 16
				in.Push(make([]float32, n), rate, ch)
			case 2:
				if in := l.AudioInput(); in != nil {
					ins = append(ins, in)
				}
			case 3:
				if len(ins) > 0 {
					i := next() % len(ins)
					ins[i].Remove()
					ins = append(ins[:i], ins[i+1:]...)
				}
			case 4:
				l.SetPlaying(next()%2 == 0)
			case 5:
				l.SetVolume(float64(next())/100, next()%2 == 0)
			case 6:
				_ = l.CurrentFrame()
			case 7:
				_ = l.Update()
				clock = clock.Add(time.Duration(next()) * time.Millisecond)
			case 8:
				l.ResetVideo()
			case 9:
				l.ReopenAudio()
			}
		}
		l.mu.Lock()
		for _, in := range l.inputs {
			if n := len(in.buf) / LiveChannels; n > int(MaxLiveAudioQueue.Seconds()*LiveSampleRate)+LiveSampleRate*8 {
				t.Fatalf("queue %d frames", n)
			}
		}
		l.mu.Unlock()
	})
}
