package vp8enc

// Quality and speed measurements on real clips (not run by default):
//
//	VP8ENC_CLIPS=a.y4m,b.y4m VP8ENC_RATES=300,600,1200 go test -run TestQualityCurve -v
//
// Optional: VP8ENC_FRAMES (default all), VP8ENC_THREADS, VP8ENC_SPEED,
// VP8ENC_LAYERS, VP8ENC_OUT (directory for .ivf output), VP8ENC_IVF
// (comma list of clip.y4m=stream.ivf pairs: measure another encoder's
// stream against its source, e.g. libvpx's).

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/vp8"
)

type y4mClip struct {
	w, h   int
	fps    float64
	frames []*video.Frame
}

func readY4M(path string, limit int) (*y4mClip, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 1<<20)
	hdr, err := br.ReadString('\n')
	if err != nil || !strings.HasPrefix(hdr, "YUV4MPEG2") {
		return nil, fmt.Errorf("%s: not y4m", path)
	}
	c := &y4mClip{fps: 30}
	for _, tok := range strings.Fields(hdr)[1:] {
		switch tok[0] {
		case 'W':
			c.w, _ = strconv.Atoi(tok[1:])
		case 'H':
			c.h, _ = strconv.Atoi(tok[1:])
		case 'F':
			if p := strings.SplitN(tok[1:], ":", 2); len(p) == 2 {
				a, _ := strconv.ParseFloat(p[0], 64)
				b, _ := strconv.ParseFloat(p[1], 64)
				if b > 0 {
					c.fps = a / b
				}
			}
		}
	}
	cw, ch := (c.w+1)/2, (c.h+1)/2
	for limit <= 0 || len(c.frames) < limit {
		line, err := br.ReadString('\n')
		if err == io.EOF {
			break
		}
		if err != nil || !strings.HasPrefix(line, "FRAME") {
			return nil, fmt.Errorf("%s: bad frame header", path)
		}
		fr := &video.Frame{Width: c.w, Height: c.h, BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1,
			Y: make([]byte, c.w*c.h), U: make([]byte, cw*ch), V: make([]byte, cw*ch), YStride: c.w, UVStride: cw}
		short := false
		for _, p := range [][]byte{fr.Y, fr.U, fr.V} {
			if _, err := io.ReadFull(br, p); err != nil {
				short = true // truncated clip: keep the complete frames
			}
		}
		if short {
			break
		}
		fr.PTS = time.Duration(float64(len(c.frames)) / c.fps * float64(time.Second))
		c.frames = append(c.frames, fr)
	}
	return c, nil
}

func planeSSE(a []byte, as int, b []byte, bs int, w, h int) float64 {
	var s float64
	for y := 0; y < h; y++ {
		ra, rb := a[y*as:y*as+w], b[y*bs:y*bs+w]
		var r int64
		for x := range ra {
			d := int64(ra[x]) - int64(rb[x])
			r += d * d
		}
		s += float64(r)
	}
	return s
}

func psnr(sse float64, n int) float64 {
	if sse == 0 {
		return 99
	}
	return 10 * math.Log10(255*255*float64(n)/sse)
}

// ssimY is the mean SSIM of the luma planes over 8x8 windows (step 4).
func ssimY(a []byte, as int, b []byte, bs int, w, h int) float64 {
	const c1, c2 = 6.5025, 58.5225
	var sum float64
	n := 0
	for y := 0; y+8 <= h; y += 4 {
		for x := 0; x+8 <= w; x += 4 {
			var sa, sb, saa, sbb, sab float64
			for j := 0; j < 8; j++ {
				for i := 0; i < 8; i++ {
					va, vb := float64(a[(y+j)*as+x+i]), float64(b[(y+j)*bs+x+i])
					sa += va
					sb += vb
					saa += va * va
					sbb += vb * vb
					sab += va * vb
				}
			}
			ma, mb := sa/64, sb/64
			va, vb := saa/64-ma*ma, sbb/64-mb*mb
			cov := sab/64 - ma*mb
			sum += (2*ma*mb + c1) * (2*cov + c2) / ((ma*ma + mb*mb + c1) * (va + vb + c2))
			n++
		}
	}
	if n == 0 {
		return 1
	}
	return sum / float64(n)
}

type qualityResult struct {
	kbps, psnrY, psnrAll, ssim float64
	msPerFrame                 float64
	dropped, keys, frames      int
}

func (r qualityResult) String() string {
	return fmt.Sprintf("kbps=%7.1f psnrY=%6.2f psnr=%6.2f ssim=%.4f ms/frame=%6.2f frames=%d dropped=%d keys=%d",
		r.kbps, r.psnrY, r.psnrAll, r.ssim, r.msPerFrame, r.frames, r.dropped, r.keys)
}

// measure decodes samples (nil = dropped frame: the previous picture is
// shown) and compares them with the source frames.
func measure(t *testing.T, c *y4mClip, samples [][]byte) qualityResult {
	d := vp8.New(video.Options{Threads: 1})
	defer d.Close()
	var res qualityResult
	var last *video.Frame
	var sseY, sseAll, ssim float64
	total := 0
	cw, ch := (c.w+1)/2, (c.h+1)/2
	for i, s := range samples {
		if s == nil {
			res.dropped++
		} else {
			total += len(s)
			if len(s) > 0 && s[0]&1 == 0 {
				res.keys++
			}
			out, err := d.Decode(media.Sample{Data: s})
			if err != nil {
				t.Fatalf("frame %d: %v", i, err)
			}
			if len(out) == 1 {
				if last != nil {
					last.Release()
				}
				last = out[0]
			}
		}
		if last == nil {
			continue
		}
		src := c.frames[i]
		y := planeSSE(src.Y, src.YStride, last.Y, last.YStride, c.w, c.h)
		u := planeSSE(src.U, src.UVStride, last.U, last.UVStride, cw, ch)
		v := planeSSE(src.V, src.UVStride, last.V, last.UVStride, cw, ch)
		sseY += psnr(y, c.w*c.h)
		sseAll += psnr(y+u+v, c.w*c.h+2*cw*ch)
		ssim += ssimY(src.Y, src.YStride, last.Y, last.YStride, c.w, c.h)
	}
	if last != nil {
		last.Release()
	}
	n := float64(len(samples))
	res.frames = len(samples)
	res.psnrY, res.psnrAll, res.ssim = sseY/n, sseAll/n, ssim/n
	res.kbps = float64(total*8) / (n / c.fps) / 1000
	return res
}

// rateStats returns the largest 1-second window rate relative to the
// target (windows after the first second, so the key frame's start-up
// burst is excluded) and the lowest level of a 1 s leaky bucket starting
// half full (seconds of the target rate; negative = underflow).
func rateStats(samples [][]byte, fps, target float64) (maxWin, minBuf float64) {
	win := max(1, int(math.Round(fps)))
	level := 0.5 * target
	minLevel := level
	for i, s := range samples {
		level = min(target, level+target/fps-float64(8*len(s)))
		minLevel = min(minLevel, level)
		if i >= 2*win-1 {
			bits := 0
			for _, x := range samples[i-win+1 : i+1] {
				bits += 8 * len(x)
			}
			maxWin = max(maxWin, float64(bits)/target)
		}
	}
	return maxWin, minLevel / target
}

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

func writeIVF(path string, w, h int, fps float64, samples [][]byte) error {
	var b bytes.Buffer
	hdr := make([]byte, 32)
	copy(hdr, "DKIF")
	binary.LittleEndian.PutUint16(hdr[6:], 32)
	copy(hdr[8:], "VP80")
	binary.LittleEndian.PutUint16(hdr[12:], uint16(w))
	binary.LittleEndian.PutUint16(hdr[14:], uint16(h))
	binary.LittleEndian.PutUint32(hdr[16:], uint32(math.Round(fps*1000)))
	binary.LittleEndian.PutUint32(hdr[20:], 1000)
	binary.LittleEndian.PutUint32(hdr[24:], uint32(len(samples)))
	b.Write(hdr)
	for i, s := range samples {
		if s == nil {
			continue
		}
		var fh [12]byte
		binary.LittleEndian.PutUint32(fh[:], uint32(len(s)))
		binary.LittleEndian.PutUint64(fh[4:], uint64(i))
		b.Write(fh[:])
		b.Write(s)
	}
	return os.WriteFile(path, b.Bytes(), 0o644)
}

func readIVF(path string) ([][]byte, []uint64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	if len(data) < 32 || string(data[:4]) != "DKIF" {
		return nil, nil, fmt.Errorf("%s: not ivf", path)
	}
	off := int(binary.LittleEndian.Uint16(data[6:]))
	var out [][]byte
	var pts []uint64
	for off+12 <= len(data) {
		n := int(binary.LittleEndian.Uint32(data[off:]))
		p := binary.LittleEndian.Uint64(data[off+4:])
		off += 12
		if n > len(data)-off {
			break
		}
		out = append(out, data[off:off+n])
		pts = append(pts, p)
		off += n
	}
	return out, pts, nil
}

func TestQualityCurve(t *testing.T) {
	clips := os.Getenv("VP8ENC_CLIPS")
	if clips == "" {
		t.Skip("VP8ENC_CLIPS not set")
	}
	rates := strings.Split(os.Getenv("VP8ENC_RATES"), ",")
	frames := envInt("VP8ENC_FRAMES", 0)
	threads := envInt("VP8ENC_THREADS", 1)
	speed := envInt("VP8ENC_SPEED", 0)
	layers := envInt("VP8ENC_LAYERS", 1)
	maxLayer := envInt("VP8ENC_MAXTID", 2) // decode only layers <= this
	outDir := os.Getenv("VP8ENC_OUT")
	for _, path := range strings.Split(clips, ",") {
		c, err := readY4M(path, frames)
		if err != nil {
			t.Fatal(err)
		}
		for _, rs := range rates {
			kbps, err := strconv.Atoi(strings.TrimSpace(rs))
			if err != nil {
				t.Fatal(err)
			}
			e := New()
			e.SetSpeed(speed)
			if err := e.Configure(video.EncoderConfig{Width: c.w, Height: c.h, FPS: c.fps, StartBitrate: kbps * 1000,
				Threads: threads, TemporalLayers: layers}); err != nil {
				t.Fatal(err)
			}
			samples := make([][]byte, len(c.frames))
			var dur time.Duration
			for i, fr := range c.frames {
				st := time.Now()
				ef, err := e.Encode(fr, false)
				dur += time.Since(st)
				if err != nil {
					t.Fatal(err)
				}
				if ef != nil && ef.TemporalID <= maxLayer {
					samples[i] = append([]byte(nil), ef.Data...)
				}
			}
			res := measure(t, c, samples)
			res.msPerFrame = float64(dur.Microseconds()) / 1000 / float64(len(c.frames))
			maxWin, minBuf := rateStats(samples, c.fps, float64(kbps*1000))
			t.Logf("%s %dx%d target=%d threads=%d speed=%d layers=%d: %v max1s=%.0f%% minbuf=%.0fms", filepath.Base(path), c.w, c.h, kbps, threads, speed, layers, res, maxWin*100, minBuf*1000)
			if outDir != "" {
				name := fmt.Sprintf("%s-%d.ivf", strings.TrimSuffix(filepath.Base(path), ".y4m"), kbps)
				if err := writeIVF(filepath.Join(outDir, name), c.w, c.h, c.fps, samples); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

// TestQualityIVF measures streams from another encoder (libvpx).
func TestQualityIVF(t *testing.T) {
	pairs := os.Getenv("VP8ENC_IVF")
	if pairs == "" {
		t.Skip("VP8ENC_IVF not set")
	}
	for _, pr := range strings.Split(pairs, ",") {
		kv := strings.SplitN(pr, "=", 2)
		if len(kv) != 2 {
			t.Fatalf("bad pair %q", pr)
		}
		s, pts, err := readIVF(kv[1])
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, p := range pts {
			n = max(n, int(p)+1)
		}
		c, err := readY4M(kv[0], n)
		if err != nil {
			t.Fatal(err)
		}
		samples := make([][]byte, len(c.frames))
		if f := envInt("VP8ENC_FRAMES", 0); f > 0 && f < len(samples) {
			samples = samples[:f]
		}
		for i, p := range pts {
			if int(p) < len(samples) {
				samples[p] = s[i]
			}
		}
		t.Logf("%s: %v", filepath.Base(kv[1]), measure(t, c, samples))
	}
}

// TestIVFMD5 prints the MD5 of all decoded frames (visible I420 planes,
// as vpxdec --i420 --md5 computes it) of the IVF files in VP8ENC_MD5.
func TestIVFMD5(t *testing.T) {
	list := os.Getenv("VP8ENC_MD5")
	if list == "" {
		t.Skip("VP8ENC_MD5 not set")
	}
	for _, p := range strings.Split(list, ",") {
		s, _, err := readIVF(p)
		if err != nil {
			t.Fatal(err)
		}
		d := vp8.New(video.Options{Threads: 1})
		h := md5.New()
		n := 0
		for i, x := range s {
			out, err := d.Decode(media.Sample{Data: x})
			if err != nil {
				t.Fatalf("%s frame %d: %v", p, i, err)
			}
			for _, f := range out {
				cw, ch := (f.Width+1)/2, (f.Height+1)/2
				for y := 0; y < f.Height; y++ {
					h.Write(f.Y[y*f.YStride : y*f.YStride+f.Width])
				}
				for y := 0; y < ch; y++ {
					h.Write(f.U[y*f.UVStride : y*f.UVStride+cw])
				}
				for y := 0; y < ch; y++ {
					h.Write(f.V[y*f.UVStride : y*f.UVStride+cw])
				}
				f.Release()
				n++
			}
		}
		d.Close()
		t.Logf("MD5 %x %s frames=%d", h.Sum(nil), filepath.Base(p), n)
	}
}
