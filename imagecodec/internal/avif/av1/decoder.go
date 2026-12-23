package av1

import (
	"sync/atomic"

	"browser/imagecodec/internal/avif/av1/post"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// decodeError carries a decoding failure out of deeply nested syntax
// functions; it is raised with panic and recovered in Decode only.
type decodeError struct{ err error }

func (d *decoder) fail(err error) {
	panic(decodeError{err})
}

// decoder holds the whole decoding state of one frame (the spec's global
// variables).
type decoder struct {
	opt Options
	seq *sequenceHeader
	fh  frameHeader
	// vs is the reference frame state of a VideoDecoder; nil for the
	// still-image decoder (Decode), which rejects inter frames.
	vs *videoState
	// still holds the recycled buffers of a still-image decode (Decode);
	// nil for a VideoDecoder.
	still *stillBufs

	// OBU extension of the current OBU.
	temporal_id, spatial_id int

	frame *frameState
	tile  tileState
	mvs   mvStack // intra block copy (intra frames)
	mvp   mvPred  // find_mv_stack output (inter frames)
	// mfRefToDst[ref] is get_relative_dist(OrderHint, OrderHints[ref]) of
	// the motion field projection (7.9.2).
	mfRefToDst [TOTAL_REFS_PER_FRAME]int
	// threads bounds the worker goroutines of a frame (VideoDecoder).
	threads int
	// frameCdf is the frame's CDF context (init_*_cdfs or load_cdfs) the
	// tiles start from; savedCdf the Saved* copy of the exit process.
	frameCdf, savedCdf *cdfContext
	// interBuf is the intermediate array of intra block copy prediction.
	interBuf []int32
	// workers are the per-goroutine decoder copies of parallel tile
	// decoding (kept across frames for their buffers); abort tells them
	// to stop after a failure elsewhere.
	workers  []*decoder
	abort    *atomic.Bool
	tileJobs []tileJob

	// Intra-frame pipelining (pipeline.go): mode is modeBoth outside the
	// pipeline; pipe is the shared state, ptile/prow the tile and row
	// being parsed, rcoefs/rpos the coefficient records being
	// reconstructed.
	mode   int
	pipe   *pipeState
	ptile  int
	prow   *sbRow
	rcoefs []int32
	rpos   int
	// postRows holds the post filter state of a frame whose filters ran
	// in the tile pipeline (postFilter then only returns the planes).
	postRows *post.Rows
}
