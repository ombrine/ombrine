package rtc

import (
	"runtime"
	"time"
)

// Limits holds every cap of the design's "Resource budget" and of the
// security section. DefaultLimits returns the production values; tests
// lower them to hit each cap cheaply. A zero field means "use the default"
// only where WithDefaults says so; code should read caps from a Limits that
// went through WithDefaults.
//
// Per-package limit structs (dtls.Limits, sctp.Limits, ...) are derived
// from these numbers by their owners.
type Limits struct {
	// Peer connections.
	MaxPeerConnectionsPerPage    int // 64
	MaxPeerConnectionsPerProcess int // 256

	// Sockets.
	MaxSocketsPerPC      int // 16
	MaxSocketsPerProcess int // 512

	// ICE, STUN, TURN, mDNS.
	MaxICEServerURLs        int           // 32 URLs in iceServers
	MaxRemoteCandidates     int           // 256 per ICE generation; excess dropped with a console warning
	MaxCandidatePairs       int           // 100 per check list
	ICECheckInterval        time.Duration // 20 ms (Ta) across a peer connection
	MaxTURNAllocations      int           // 8 per peer connection
	MaxMDNSNamesPerPC       int           // 16
	MaxMDNSNamesPerProcess  int           // 256
	MaxMDNSResolutionsPerPC int           // 8 concurrent
	MDNSResolveTimeout      time.Duration // 3 s

	// SDP.
	MaxMediaSections int // 1024 (transceivers + application)
	MaxSDPBytes      int // 1 MiB
	MaxSDPLineBytes  int // 64 KiB

	// DTLS.
	MaxDTLSHandshakeMessage    int           // 32 KiB per handshake message
	MaxDTLSReassembly          int           // 64 KiB total reassembly
	MaxDTLSCertificateChain    int           // 16 KiB
	MinRSABits, MaxRSABits     int           // 1024, 8192
	DTLSRetransmitMin          time.Duration // 1 s
	DTLSRetransmitMax          time.Duration // 60 s
	DTLSHandshakeTimeout       time.Duration // 30 s overall
	DTLSReplayWindow           int           // 64 records
	MaxEarlyDataBytes          int           // 64 KiB parked while AwaitingFingerprint
	AwaitingFingerprintTimeout time.Duration // 30 s

	// SRTP, RTP, RTCP.
	SRTPReplayWindow        int // 1024 packets (SFU reordering)
	SRTCPReplayWindow       int // 64
	MaxSSRCs                int // 1024 SSRC contexts per session (LRU eviction of unannounced ones)
	MaxUnsignalledSSRCs     int // 32
	MaxRTCPCompoundPackets  int // 64 packets per compound datagram
	MaxSimulcastLayers      int // 3 per sender
	MaxPacketBufferPackets  int // 2048 per video stream
	MaxFrameBytes           int // 4 MiB
	MaxFramePackets         int // 2048
	MaxFrameBufferFrames    int // 512
	MaxFrameBufferDuration  time.Duration
	MaxNACKList             int           // 1000 entries
	MaxAudioJitterPackets   int           // 200
	MaxAudioJitterDuration  time.Duration // 4 s
	KeyFrameRequestInterval time.Duration // 1 s (rate limit for PLI/FIR after a flush)

	// Decoders and encoders (per page).
	MaxVideoWidth, MaxVideoHeight int   // 3840 x 2160 for RTC decoding
	MaxVideoPixels                int   // 16 MP
	MaxDecodersPerPage            int   // 50 actually decoding
	MaxDecodePixelsPerSecond      int64 // 250 MP/s per page
	MaxEncoderLayers              int   // 3 layers per sending track
	MaxSendingVideoTracksPerPage  int   // 4
	MaxEncoderThreads             int   // min(4, NumCPU/2), at least 1

	// Memory.
	MaxBufferedMediaPerPC      int64 // 64 MiB
	MaxBufferedMediaPerProcess int64 // 512 MiB

	// SCTP and data channels.
	MaxDataChannels         int   // 1024 open channels per peer connection
	MaxDataChannelBuffered  int64 // 16 MiB bufferedAmount per channel
	MaxMessageSize          int   // 262144, advertised max-message-size
	SCTPReceiveWindow       int   // 1 MiB
	MaxSCTPReassembly       int   // 2 MiB per association
	MaxMessageEventsPerTask int   // 256 data-channel message events per page task

	// Stats, bitrate, encoded transforms.
	MaxStatsObjects   int           // 4096 per report
	MaxSendBitrate    int64         // 20 Mb/s per peer connection
	MaxTransformQueue int           // 64 frames held by an encoded transform
	MaxTransformHold  time.Duration // 1 s
}

// DefaultLimits returns the production caps.
func DefaultLimits() Limits {
	threads := runtime.NumCPU() / 2
	if threads > 4 {
		threads = 4
	}
	if threads < 1 {
		threads = 1
	}
	return Limits{
		MaxPeerConnectionsPerPage:    64,
		MaxPeerConnectionsPerProcess: 256,

		MaxSocketsPerPC:      16,
		MaxSocketsPerProcess: 512,

		MaxICEServerURLs:        32,
		MaxRemoteCandidates:     256,
		MaxCandidatePairs:       100,
		ICECheckInterval:        20 * time.Millisecond,
		MaxTURNAllocations:      8,
		MaxMDNSNamesPerPC:       16,
		MaxMDNSNamesPerProcess:  256,
		MaxMDNSResolutionsPerPC: 8,
		MDNSResolveTimeout:      3 * time.Second,

		MaxMediaSections: 1024,
		MaxSDPBytes:      1 << 20,
		MaxSDPLineBytes:  64 << 10,

		MaxDTLSHandshakeMessage:    32 << 10,
		MaxDTLSReassembly:          64 << 10,
		MaxDTLSCertificateChain:    16 << 10,
		MinRSABits:                 1024,
		MaxRSABits:                 8192,
		DTLSRetransmitMin:          time.Second,
		DTLSRetransmitMax:          60 * time.Second,
		DTLSHandshakeTimeout:       30 * time.Second,
		DTLSReplayWindow:           64,
		MaxEarlyDataBytes:          64 << 10,
		AwaitingFingerprintTimeout: 30 * time.Second,

		SRTPReplayWindow:        1024,
		SRTCPReplayWindow:       64,
		MaxSSRCs:                1024,
		MaxUnsignalledSSRCs:     32,
		MaxRTCPCompoundPackets:  64,
		MaxSimulcastLayers:      3,
		MaxPacketBufferPackets:  2048,
		MaxFrameBytes:           4 << 20,
		MaxFramePackets:         2048,
		MaxFrameBufferFrames:    512,
		MaxFrameBufferDuration:  10 * time.Second,
		MaxNACKList:             1000,
		MaxAudioJitterPackets:   200,
		MaxAudioJitterDuration:  4 * time.Second,
		KeyFrameRequestInterval: time.Second,

		MaxVideoWidth:                3840,
		MaxVideoHeight:               2160,
		MaxVideoPixels:               16 << 20,
		MaxDecodersPerPage:           50,
		MaxDecodePixelsPerSecond:     250_000_000,
		MaxEncoderLayers:             3,
		MaxSendingVideoTracksPerPage: 4,
		MaxEncoderThreads:            threads,

		MaxBufferedMediaPerPC:      64 << 20,
		MaxBufferedMediaPerProcess: 512 << 20,

		MaxDataChannels:         1024,
		MaxDataChannelBuffered:  16 << 20,
		MaxMessageSize:          262144,
		SCTPReceiveWindow:       1 << 20,
		MaxSCTPReassembly:       2 << 20,
		MaxMessageEventsPerTask: 256,

		MaxStatsObjects:   4096,
		MaxSendBitrate:    20_000_000,
		MaxTransformQueue: 64,
		MaxTransformHold:  time.Second,
	}
}

// WithDefaults returns l with every zero (or negative) field replaced by
// its DefaultLimits value, so a test can set only the caps it exercises.
func (l Limits) WithDefaults() Limits {
	d := DefaultLimits()
	fillInt := func(v *int, dv int) {
		if *v <= 0 {
			*v = dv
		}
	}
	fillInt64 := func(v *int64, dv int64) {
		if *v <= 0 {
			*v = dv
		}
	}
	fillDur := func(v *time.Duration, dv time.Duration) {
		if *v <= 0 {
			*v = dv
		}
	}
	fillInt(&l.MaxPeerConnectionsPerPage, d.MaxPeerConnectionsPerPage)
	fillInt(&l.MaxPeerConnectionsPerProcess, d.MaxPeerConnectionsPerProcess)
	fillInt(&l.MaxSocketsPerPC, d.MaxSocketsPerPC)
	fillInt(&l.MaxSocketsPerProcess, d.MaxSocketsPerProcess)
	fillInt(&l.MaxICEServerURLs, d.MaxICEServerURLs)
	fillInt(&l.MaxRemoteCandidates, d.MaxRemoteCandidates)
	fillInt(&l.MaxCandidatePairs, d.MaxCandidatePairs)
	fillDur(&l.ICECheckInterval, d.ICECheckInterval)
	fillInt(&l.MaxTURNAllocations, d.MaxTURNAllocations)
	fillInt(&l.MaxMDNSNamesPerPC, d.MaxMDNSNamesPerPC)
	fillInt(&l.MaxMDNSNamesPerProcess, d.MaxMDNSNamesPerProcess)
	fillInt(&l.MaxMDNSResolutionsPerPC, d.MaxMDNSResolutionsPerPC)
	fillDur(&l.MDNSResolveTimeout, d.MDNSResolveTimeout)
	fillInt(&l.MaxMediaSections, d.MaxMediaSections)
	fillInt(&l.MaxSDPBytes, d.MaxSDPBytes)
	fillInt(&l.MaxSDPLineBytes, d.MaxSDPLineBytes)
	fillInt(&l.MaxDTLSHandshakeMessage, d.MaxDTLSHandshakeMessage)
	fillInt(&l.MaxDTLSReassembly, d.MaxDTLSReassembly)
	fillInt(&l.MaxDTLSCertificateChain, d.MaxDTLSCertificateChain)
	fillInt(&l.MinRSABits, d.MinRSABits)
	fillInt(&l.MaxRSABits, d.MaxRSABits)
	fillDur(&l.DTLSRetransmitMin, d.DTLSRetransmitMin)
	fillDur(&l.DTLSRetransmitMax, d.DTLSRetransmitMax)
	fillDur(&l.DTLSHandshakeTimeout, d.DTLSHandshakeTimeout)
	fillInt(&l.DTLSReplayWindow, d.DTLSReplayWindow)
	fillInt(&l.MaxEarlyDataBytes, d.MaxEarlyDataBytes)
	fillDur(&l.AwaitingFingerprintTimeout, d.AwaitingFingerprintTimeout)
	fillInt(&l.SRTPReplayWindow, d.SRTPReplayWindow)
	fillInt(&l.SRTCPReplayWindow, d.SRTCPReplayWindow)
	fillInt(&l.MaxSSRCs, d.MaxSSRCs)
	fillInt(&l.MaxUnsignalledSSRCs, d.MaxUnsignalledSSRCs)
	fillInt(&l.MaxRTCPCompoundPackets, d.MaxRTCPCompoundPackets)
	fillInt(&l.MaxSimulcastLayers, d.MaxSimulcastLayers)
	fillInt(&l.MaxPacketBufferPackets, d.MaxPacketBufferPackets)
	fillInt(&l.MaxFrameBytes, d.MaxFrameBytes)
	fillInt(&l.MaxFramePackets, d.MaxFramePackets)
	fillInt(&l.MaxFrameBufferFrames, d.MaxFrameBufferFrames)
	fillDur(&l.MaxFrameBufferDuration, d.MaxFrameBufferDuration)
	fillInt(&l.MaxNACKList, d.MaxNACKList)
	fillInt(&l.MaxAudioJitterPackets, d.MaxAudioJitterPackets)
	fillDur(&l.MaxAudioJitterDuration, d.MaxAudioJitterDuration)
	fillDur(&l.KeyFrameRequestInterval, d.KeyFrameRequestInterval)
	fillInt(&l.MaxVideoWidth, d.MaxVideoWidth)
	fillInt(&l.MaxVideoHeight, d.MaxVideoHeight)
	fillInt(&l.MaxVideoPixels, d.MaxVideoPixels)
	fillInt(&l.MaxDecodersPerPage, d.MaxDecodersPerPage)
	fillInt64(&l.MaxDecodePixelsPerSecond, d.MaxDecodePixelsPerSecond)
	fillInt(&l.MaxEncoderLayers, d.MaxEncoderLayers)
	fillInt(&l.MaxSendingVideoTracksPerPage, d.MaxSendingVideoTracksPerPage)
	fillInt(&l.MaxEncoderThreads, d.MaxEncoderThreads)
	fillInt64(&l.MaxBufferedMediaPerPC, d.MaxBufferedMediaPerPC)
	fillInt64(&l.MaxBufferedMediaPerProcess, d.MaxBufferedMediaPerProcess)
	fillInt(&l.MaxDataChannels, d.MaxDataChannels)
	fillInt64(&l.MaxDataChannelBuffered, d.MaxDataChannelBuffered)
	fillInt(&l.MaxMessageSize, d.MaxMessageSize)
	fillInt(&l.SCTPReceiveWindow, d.SCTPReceiveWindow)
	fillInt(&l.MaxSCTPReassembly, d.MaxSCTPReassembly)
	fillInt(&l.MaxMessageEventsPerTask, d.MaxMessageEventsPerTask)
	fillInt(&l.MaxStatsObjects, d.MaxStatsObjects)
	fillInt64(&l.MaxSendBitrate, d.MaxSendBitrate)
	fillInt(&l.MaxTransformQueue, d.MaxTransformQueue)
	fillDur(&l.MaxTransformHold, d.MaxTransformHold)
	return l
}
