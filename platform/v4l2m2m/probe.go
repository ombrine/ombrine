//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"browser/internal/androidenv"
)

const (
	maxProbeNodes = 64
	probeTimeout  = 2 * time.Second
	probeBudget   = 10 * time.Second
)

// Probe lists the stateful codec devices of this machine (an empty slice,
// never an error, when there are none). It opens every /dev/videoN node
// (at most 64, within a 10 s budget), keeps the memory-to-memory ones and
// classifies them by which queue carries compressed formats.
func Probe() []Device { return probe(sysBackend, probeBudget) }

func probe(b backend, budget time.Duration) []Device {
	out := []Device{}
	start := time.Now()
	paths := b.list()
	if len(paths) > maxProbeNodes {
		paths = paths[:maxProbeNodes]
	}
	for _, p := range paths {
		if time.Since(start) > budget {
			break
		}
		d, err := b.open(p, probeTimeout)
		if err != nil {
			continue
		}
		dev, ok := probeOne(d, p)
		_ = d.close()
		if ok {
			out = append(out, dev)
		}
	}
	return out
}

func probeOne(d device, path string) (dev Device, ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	ci, m2m, err := queryCaps(d)
	if err != nil || !m2m {
		return Device{}, false
	}
	dev = Device{Path: path, Driver: ci.driver, Card: ci.card}
	outT, capT := bufTypes(ci.mplane)
	outF, err1 := enumFormats(d, outT)
	capF, err2 := enumFormats(d, capT)
	if err1 != nil || err2 != nil {
		return Device{}, false
	}
	hasRaw := func(l []fmtDesc) bool {
		for _, f := range l {
			if _, ok := rawKindOf(f.fourcc, ci.mplane); ok {
				return true
			}
		}
		return false
	}
	var coded []uint32
	if hasRaw(capF) {
		for _, f := range outF {
			if c, ok := codecOf(f.fourcc); ok {
				dev.Decode = append(dev.Decode, c)
				coded = append(coded, f.fourcc)
			}
		}
	}
	if hasRaw(outF) {
		for _, f := range capF {
			if c, ok := codecOf(f.fourcc); ok && f.fourcc != pixAV1 {
				dev.Encode = append(dev.Encode, c)
				coded = append(coded, f.fourcc)
			}
		}
	}
	if len(dev.Decode)+len(dev.Encode) == 0 {
		return Device{}, false
	}
	for _, f := range coded {
		w, h := maxFrameSize(d, f)
		dev.MaxW, dev.MaxH = max(dev.MaxW, w), max(dev.MaxH, h)
	}
	return dev, true
}

// listVideoNodes returns /dev/videoN paths in numeric order.
func listVideoNodes() []string {
	if androidenv.Active() {
		return nil // GOOS=linux inside the Android app sandbox: /dev is not listable
	}
	ents, err := os.ReadDir("/dev")
	if err != nil {
		return nil
	}
	var nums []int
	for _, e := range ents {
		n, ok := strings.CutPrefix(e.Name(), "video")
		if !ok || n == "" || len(n) > 4 {
			continue
		}
		if v, err := strconv.Atoi(n); err == nil && v >= 0 {
			nums = append(nums, v)
		}
	}
	sort.Ints(nums)
	if len(nums) > maxProbeNodes {
		nums = nums[:maxProbeNodes]
	}
	paths := make([]string, len(nums))
	for i, v := range nums {
		paths[i] = "/dev/video" + strconv.Itoa(v)
	}
	return paths
}
