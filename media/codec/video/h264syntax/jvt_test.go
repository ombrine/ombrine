package h264syntax

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestJVTConformance parses every JVT conformance bitstream found under
// $BROWSERGO_JVT_DIR (one directory per stream, holding the bitstream and
// the reference YUV) through a Session. It checks that the stream parses
// without error, that the number of Output events matches the reference
// YUV frame count, and that output order has strictly increasing POC
// within each IDR/MMCO5 period. The streams are ITU-T material and are
// not part of the repository.
func TestJVTConformance(t *testing.T) {
	root := os.Getenv("BROWSERGO_JVT_DIR")
	if root == "" {
		t.Skip("BROWSERGO_JVT_DIR not set")
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var parsed, matched, total, noRef int
	var report []string
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		dir := filepath.Join(root, d.Name())
		var streams, yuvs []string
		filepath.WalkDir(dir, func(p string, e os.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return nil
			}
			switch strings.ToLower(filepath.Ext(p)) {
			case ".264", ".jsv", ".avc", ".26l", ".h264", ".jvt", ".bit", ".bin":
				streams = append(streams, p)
			case ".yuv", ".qcif":
				yuvs = append(yuvs, p)
			}
			return nil
		})
		if len(streams) != 1 {
			report = append(report, fmt.Sprintf("%-28s SKIP (%d bitstreams)", d.Name(), len(streams)))
			continue
		}
		total++
		line, ok, match, haveRef := runJVT(t, streams[0], yuvs)
		if ok {
			parsed++
		}
		if match {
			matched++
		}
		if !haveRef {
			noRef++
		}
		report = append(report, fmt.Sprintf("%-28s %s", d.Name(), line))
	}
	sort.Strings(report)
	for _, l := range report {
		t.Log(l)
	}
	t.Logf("JVT: %d streams, %d parsed without error, %d frame counts match, %d without reference YUV", total, parsed, matched, noRef)
}

func featureNames(f Features) string {
	names := []struct {
		f Features
		n string
	}{
		{FeatureFMO, "FMO"}, {FeatureASO, "ASO"}, {FeatureRedundantSlices, "redundant"},
		{FeatureDataPartitioning, "DP"}, {Feature444, "444"}, {Feature422, "422"},
		{FeatureMonochrome, "mono"}, {FeatureHighBitDepth, "hbd"}, {FeatureSeparatePlanes, "planes"},
		{FeatureInterlaced, "interlaced"}, {FeatureFrameNumGap, "gap"}, {FeatureSPSwitching, "SP/SI"},
		{FeatureMVC, "MVC"},
	}
	var out []string
	for _, n := range names {
		if f&n.f != 0 {
			out = append(out, n.n)
		}
	}
	return strings.Join(out, ",")
}

func runJVT(t *testing.T, stream string, yuvs []string) (line string, ok, match, haveRef bool) {
	data, err := os.ReadFile(stream)
	if err != nil {
		return "read error: " + err.Error(), false, false, true
	}
	s := NewSession(Limits{})
	var outputs int
	var firstErr error
	var nerr int
	var orderErr string
	var lastPOC int32
	var havePOC bool
	var sps *SPS
	nextID := 0
	check := func(evs []Event) {
		for _, e := range evs {
			switch e.Kind {
			case EventNewSequence:
				if sps == nil {
					sps = e.SPS
				}
			case EventPictureStart:
				if !e.Pic.SecondField {
					e.Pic.ID = nextID
					nextID++
				}
			case EventOutput:
				outputs++
				f := e.Pic
				if f == nil {
					orderErr = "output without picture"
					continue
				}
				poc := e.POC
				if f.IDR || f.MMCO5 {
					havePOC = false
				}
				if havePOC && poc <= lastPOC && orderErr == "" {
					orderErr = fmt.Sprintf("output %d: POC %d after %d", outputs, poc, lastPOC)
				}
				lastPOC, havePOC = poc, true
			}
		}
	}
	b := data
	for {
		nal, rest, more := NextAnnexB(b)
		if !more {
			break
		}
		b = rest
		evs, err := s.Push(nal)
		check(evs)
		if err != nil {
			nerr++
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	evs, _ := s.Flush()
	check(evs)
	feat := featureNames(s.Features())
	if sps == nil {
		return "no SPS activated; err=" + fmt.Sprint(firstErr), false, false, true
	}
	_, _, w, h := sps.CropRect()
	bps := 1
	if sps.BitDepthLuma > 8 || sps.BitDepthChroma > 8 {
		bps = 2
	}
	var sizes []int
	switch sps.ChromaFormatIdc {
	case 0:
		sizes = []int{w * h * 3 / 2 * bps, w * h * bps}
	case 1:
		sizes = []int{w * h * 3 / 2 * bps}
	case 2:
		sizes = []int{w * h * 2 * bps}
	case 3:
		sizes = []int{w * h * 3 * bps}
	}
	var expect []string
	for _, y := range yuvs {
		fi, err := os.Stat(y)
		if err != nil {
			continue
		}
		for _, fs := range sizes {
			if fi.Size()%int64(fs) == 0 {
				n := int(fi.Size() / int64(fs))
				expect = append(expect, fmt.Sprint(n))
				if n == outputs {
					match = true
				}
			}
		}
	}
	ok = firstErr == nil && orderErr == ""
	line = fmt.Sprintf("out=%d ref=%v %dx%d match=%v feat=[%s]", outputs, expect, w, h, match, feat)
	if firstErr != nil {
		line += fmt.Sprintf(" errors=%d first=%v", nerr, firstErr)
	}
	if orderErr != "" {
		line += " ORDER: " + orderErr
	}
	haveRef = len(yuvs) > 0
	if !haveRef {
		line += " (no reference YUV)"
	}
	if (haveRef && !match) || !ok {
		t.Errorf("%s: %s", filepath.Base(stream), line)
	}
	return line, ok, match, haveRef
}
