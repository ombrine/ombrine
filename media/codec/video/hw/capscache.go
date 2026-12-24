package hw

import (
	"encoding/json"
	"errors"
	"slices"

	"browser/media"
)

// The capability snapshot FreezeCaps takes at start comes from the
// previous run, saved in the profile: MarshalCaps writes it, ParseCaps
// reads it back. The file is untrusted input (another program may have
// written it): ParseCaps bounds its size and every field the way the
// media helper's probe replies are bounded (remote/proto.go).

// capsFileVersion changes whenever the format does; older files are
// ignored (a synchronous probe at the next start).
const capsFileVersion = 1

const (
	maxCapsFile     = 256 << 10
	maxCapsBackends = 8
	maxCapsPer      = 64
	maxCapsList     = 32
)

type capsFile struct {
	Version  int                     `json:"version"`
	Key      string                  `json:"key"`
	Backends map[string][]Capability `json:"backends"`
}

// MarshalCaps encodes capabilities by backend name (ProbedCaps) with a key
// naming what they depend on (the executable, the environment): ParseCaps
// returns nothing when the key differs.
func MarshalCaps(key string, caps map[string][]Capability) ([]byte, error) {
	if len(caps) > maxCapsBackends {
		return nil, errors.New("hw: too many backends")
	}
	return json.Marshal(capsFile{Version: capsFileVersion, Key: key, Backends: caps})
}

// ParseCaps decodes a snapshot written by MarshalCaps for key. It returns
// an error when the data is malformed, out of bounds, of another format
// version or for another key.
func ParseCaps(key string, b []byte) (map[string][]Capability, error) {
	if len(b) > maxCapsFile {
		return nil, errors.New("hw: capability snapshot too large")
	}
	var f capsFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, err
	}
	if f.Version != capsFileVersion || f.Key != key {
		return nil, errors.New("hw: capability snapshot is stale")
	}
	if len(f.Backends) > maxCapsBackends {
		return nil, errors.New("hw: too many backends in capability snapshot")
	}
	for name, caps := range f.Backends {
		if name == "" || len(name) > 64 || len(caps) > maxCapsPer {
			return nil, errors.New("hw: bad backend in capability snapshot")
		}
		for i := range caps {
			if !validCap(&caps[i]) {
				return nil, errors.New("hw: bad capability in capability snapshot")
			}
		}
		if caps == nil {
			f.Backends[name] = []Capability{}
		}
	}
	if f.Backends == nil {
		f.Backends = map[string][]Capability{}
	}
	return f.Backends, nil
}

var snapshotCodecs = []string{media.CodecH264, media.CodecHEVC, media.CodecVP8, media.CodecVP9, media.CodecAV1}

func validCap(c *Capability) bool {
	inRange := func(v, lo, hi int) bool { return v >= lo && v <= hi }
	allIn := func(l []int, lo, hi int) bool {
		if len(l) > maxCapsList {
			return false
		}
		for _, v := range l {
			if !inRange(v, lo, hi) {
				return false
			}
		}
		return true
	}
	return slices.Contains(snapshotCodecs, c.Codec) &&
		inRange(int(c.Accel), int(AccelUnknown), int(AccelSoftware)) &&
		allIn(c.Profiles, 0, 255) && allIn(c.BitDepths, 8, 16) &&
		inRange(c.MaxWidth, 0, media.MaxVideoWidth) && inRange(c.MaxHeight, 0, media.MaxVideoHeight) &&
		inRange(c.MinWidth, 0, media.MaxVideoWidth) && inRange(c.MinHeight, 0, media.MaxVideoHeight) &&
		inRange(c.MaxLevel, 0, 255) &&
		inRange(int(c.Framing), int(FramingAnnexB), int(FramingParsed)) &&
		inRange(c.MaxTemporalLayers, 0, 8)
}
