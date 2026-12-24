//go:build ignore

// aboutombrine_gen synthesizes aboutombrine_croak.wav, a ~1 s original
// approximation of an ombrine (Argyrosomus regius) drumming with its
// swim bladder: low-frequency pulsed tone bursts at ~20-25 pulses/s
// around 150-300 Hz with a decaying envelope. Run with `go generate ./engine`.
package main

import (
	"encoding/binary"
	"log"
	"math"
	"os"
)

func main() {
	const (
		sampleRate = 16000
		durationS  = 1.0
		numSamples = int(sampleRate * durationS)
		twoPi      = 2 * math.Pi
	)

	// Build ~21 drum pulses across 0.03 s..0.94 s (~23 pulses/s slowing
	// gently to ~20 pulses/s, like a croaker's swim-bladder call).
	var pulseTimes []float64
	for t, i := 0.03, 0; t < 0.93; i++ {
		pulseTimes = append(pulseTimes, t)
		rate := 23.5 - 3.5*(t/0.93) // 23.5 -> 20.0 pulses/s
		t += 1.0 / rate
	}

	raw := make([]float64, numSamples)
	var peak float64
	for n := 0; n < numSamples; n++ {
		t := float64(n) / sampleRate
		// Phrase envelope: quick swell at the start, natural decay over the tail.
		phrase := 1.0
		if t < 0.09 {
			phrase = math.Sin((t / 0.09) * (math.Pi / 2))
		} else {
			u := (t - 0.09) / (durationS - 0.09)
			phrase = math.Exp(-1.65 * u)
		}

		var s float64
		for k, pt := range pulseTimes {
			dt := t - pt
			if dt < 0 || dt > 0.06 {
				continue
			}
			// Fast attack (~1.8 ms) and crisp swim-bladder resonance decay (~9.5 ms).
			attack := 1.0 - math.Exp(-dt/0.0018)
			decay := math.Exp(-dt / 0.0095)
			env := attack * decay

			// Slight pitch variation per pulse and gentle downward pitch bend
			// within each drumbeat, centered in the 160-240 Hz band.
			f0 := 225.0 - 20.0*float64(k)/float64(len(pulseTimes))
			// Instantaneous frequency f(dt) = f0 - 55*(1 - exp(-dt/0.012)):
			// integrated phase gives a smooth chirp without phase jumps.
			phase := twoPi * ((f0-55.0)*dt + 55.0*0.012*(1.0-math.Exp(-dt/0.012)))
			// Fundamental plus hollow swim-bladder overtones.
			tone := math.Sin(phase) +
				0.35*math.Sin(2.0*phase+0.4)*math.Exp(-dt/0.006) +
				0.12*math.Sin(3.0*phase+0.9)*math.Exp(-dt/0.004)
			s += env * tone
		}

		// Smooth fade-out at the very end to avoid any click.
		if rem := durationS - t; rem < 0.03 {
			s *= rem / 0.03
		}
		v := s * phrase
		raw[n] = v
		if a := math.Abs(v); a > peak {
			peak = a
		}
	}

	// Normalize to ~0.78 full scale and encode as mono 16-bit little-endian PCM WAV.
	scale := 0.0
	if peak > 0 {
		scale = (0.78 * 32767.0) / peak
	}
	dataBytes := numSamples * 2
	wav := make([]byte, 44+dataBytes)
	copy(wav[0:4], "RIFF")
	binary.LittleEndian.PutUint32(wav[4:8], uint32(36+dataBytes))
	copy(wav[8:12], "WAVE")
	copy(wav[12:16], "fmt ")
	binary.LittleEndian.PutUint32(wav[16:20], 16)         // PCM fmt chunk size
	binary.LittleEndian.PutUint16(wav[20:22], 1)          // PCM format
	binary.LittleEndian.PutUint16(wav[22:24], 1)          // mono
	binary.LittleEndian.PutUint32(wav[24:28], sampleRate) // sample rate
	binary.LittleEndian.PutUint32(wav[28:32], sampleRate*2)
	binary.LittleEndian.PutUint16(wav[32:34], 2)  // block align
	binary.LittleEndian.PutUint16(wav[34:36], 16) // bits per sample
	copy(wav[36:40], "data")
	binary.LittleEndian.PutUint32(wav[40:44], uint32(dataBytes))
	for i, v := range raw {
		q := int(math.Round(v * scale))
		if q > 32767 {
			q = 32767
		} else if q < -32768 {
			q = -32768
		}
		binary.LittleEndian.PutUint16(wav[44+2*i:46+2*i], uint16(int16(q)))
	}

	if err := os.WriteFile("aboutombrine_croak.wav", wav, 0o644); err != nil {
		log.Fatal(err)
	}
}
