package org.ombrine.browser;

import java.nio.charset.StandardCharsets;

/**
 * The media helper protocol, as the media service speaks it: the Java
 * mirror of the subset of media/codec/video/hw/remote/proto.go that a
 * decode-only helper needs. Messages are little-endian: a 16-byte header
 * (op u16, flags u16, token u32, session u32, channel u32) and fixed-width
 * fields; the stream carries each message after a 4-byte little-endian
 * length (remote.StreamConn). Every read is bounded and the first failure
 * sticks, like the Go reader: nothing here throws on bad input.
 *
 * Pure Java (no Android classes), so that it can be exercised on a JDK.
 */
final class MediaProto {
    private MediaProto() {}

    static final int VERSION = 1;
    static final int MAX_MESSAGE = 64 << 10;
    static final int HEADER = 16;
    static final int MAX_STRING = 512;
    static final int MAX_CAPS = 64;
    static final int MAX_LIST = 32;
    static final int MAX_CONFIG = 32 << 10;
    static final int MAX_FRAMES = 32;
    static final int MAX_DIM = 8192;            // media.MaxVideoWidth
    static final long MAX_PIXELS = 8192L * 4352; // media.MaxVideoPixels
    static final int MAX_SAMPLE = 32 << 20;     // media.MaxSampleSize
    static final int MAX_CHANNELS = 16;
    static final long MIN_CHANNEL = 1 << 20;
    static final long MAX_CHANNEL = 256 << 20;
    static final long MAX_ARENA = 768L << 20;
    static final int ARENA_ALIGN = 4096;
    static final int MAX_RELEASE = 64;
    static final long MAX_DURATION = 1000L * 24 * 3600 * 1000_000_000L; // ns
    static final long NO_CHANNEL = 0xffffffffL;

    // Ops (remote.Op): numbers are part of the protocol.
    static final int OP_HELLO = 1, OP_PROBE = 2, OP_OPEN_DECODER = 3, OP_DECODE = 4, OP_MORE = 5,
            OP_FLUSH = 6, OP_CLOSE = 7, OP_OPEN_ENCODER = 8, OP_ENC_CONFIGURE = 9, OP_ENCODE = 10,
            OP_ENC_RATES = 11, OP_ENC_RECOVERY = 12, OP_ENC_SPEED = 13, OP_PING = 14, OP_REPLY = 15,
            OP_TEST = 16, OP_RELEASE = 17, OP_SET_SURFACE = 18, OP_PRESENT = 19, OP_COUNT = 20;

    // Header flags for surface-mode decoding.
    static final int FLAG_SURFACE = 1;        // OP_OPEN_DECODER carries trailing surfaceID u32
    static final int FLAG_SURFACE_FRAMES = 2; // OP_REPLY carries surface-mode frame metadata (no shm copy)

    // Statuses (remote.Status).
    static final int ST_OK = 0, ST_UNSUPPORTED = 1, ST_CORRUPT = 2, ST_TOO_LARGE = 3, ST_NEED_KEY = 4,
            ST_BUDGET = 5, ST_CLOSED = 6, ST_PROTOCOL = 7, ST_INTERNAL = 8;

    // Test kinds (remote.TestCrash...).
    static final int TEST_CRASH = 1, TEST_HANG = 2, TEST_PANIC = 3;

    // hw.Accel, hw.Framing.
    static final int ACCEL_UNKNOWN = 0, ACCEL_HARDWARE = 1, ACCEL_SOFTWARE = 2;
    static final int FRAMING_ANNEXB = 0;

    static final String H264 = "h264", HEVC = "hevc", VP8 = "vp8", VP9 = "vp9", AV1 = "av1";

    static boolean knownCodec(String c) {
        return H264.equals(c) || HEVC.equals(c) || VP8.equals(c) || VP9.equals(c) || AV1.equals(c);
    }

    /** Short lowercase identifiers (remote.validName). */
    static boolean validName(String s) {
        if (s == null || s.isEmpty() || s.length() > 32) return false;
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            if (!(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_')) return false;
        }
        return true;
    }

    /** Packed 4:2:0 8-bit frame size; -1 for impossible sizes. */
    static long frameBytes(int w, int h) {
        if (w <= 0 || h <= 0 || w > MAX_DIM || h > MAX_DIM) return -1;
        long cw = (w + 1) / 2, ch = (h + 1) / 2;
        return (long) w * h + 2 * cw * ch;
    }

    /** The message header. */
    static final class Header {
        int op, flags;
        long token, session, channel;
    }

    /** Field reader over one message; the first failure sticks. */
    static final class Reader {
        private final byte[] b;
        private int p;
        private final int end;
        boolean err;

        Reader(byte[] b, int off, int len) {
            this.b = b;
            this.p = off;
            this.end = off + len;
        }

        private boolean need(long n) {
            if (err || n < 0 || n > end - p) {
                err = true;
                p = end;
                return false;
            }
            return true;
        }

        int u16() {
            if (!need(2)) return 0;
            int v = (b[p] & 0xff) | (b[p + 1] & 0xff) << 8;
            p += 2;
            return v;
        }

        long u32() {
            if (!need(4)) return 0;
            long v = (b[p] & 0xffL) | (b[p + 1] & 0xffL) << 8 | (b[p + 2] & 0xffL) << 16 | (b[p + 3] & 0xffL) << 24;
            p += 4;
            return v;
        }

        long u64() {
            if (!need(8)) return 0;
            long v = 0;
            for (int i = 7; i >= 0; i--) v = v << 8 | (b[p + i] & 0xffL);
            p += 8;
            return v;
        }

        /** A signed 64-bit value in [lo, hi]. */
        long i64(long lo, long hi) {
            long v = u64();
            if (err) return 0;
            if (v < lo || v > hi) {
                err = true;
                p = end;
                return 0;
            }
            return v;
        }

        int int32(long lo, long hi) { return (int) i64(lo, hi); }

        long dur() { return i64(-MAX_DURATION, MAX_DURATION); }

        boolean bool() {
            if (!need(1)) return false;
            int v = b[p++] & 0xff;
            if (v > 1) {
                err = true;
                p = end;
                return false;
            }
            return v == 1;
        }

        /** A length-prefixed byte string of at most max bytes (a copy). */
        byte[] bytes(int max) {
            long n = u32();
            if (err) return null;
            if (n > max || !need(n)) {
                err = true;
                p = end;
                return null;
            }
            byte[] out = new byte[(int) n];
            System.arraycopy(b, p, out, 0, (int) n);
            p += (int) n;
            return out;
        }

        String str() {
            byte[] v = bytes(MAX_STRING);
            return v == null ? "" : new String(v, StandardCharsets.UTF_8);
        }

        /** True when every byte was read and nothing failed. */
        boolean done() {
            if (!err && p != end) err = true;
            return !err;
        }
    }

    /** Parses the header; null when the message is not well formed. */
    static Header header(Reader r) {
        Header h = new Header();
        h.op = r.u16();
        h.flags = r.u16();
        h.token = r.u32();
        h.session = r.u32();
        h.channel = r.u32();
        if (r.err || h.op == 0 || h.op >= OP_COUNT) return null;
        return h;
    }

    /** Growable little-endian message writer. */
    static final class Writer {
        byte[] b = new byte[256];
        int n;

        private void room(int k) {
            if (b.length - n < k) {
                byte[] nb = new byte[Math.max(b.length * 2, n + k)];
                System.arraycopy(b, 0, nb, 0, n);
                b = nb;
            }
        }

        Writer u16(int v) { room(2); b[n++] = (byte) v; b[n++] = (byte) (v >> 8); return this; }

        Writer u32(long v) {
            room(4);
            for (int i = 0; i < 4; i++) b[n++] = (byte) (v >> (8 * i));
            return this;
        }

        Writer u64(long v) {
            room(8);
            for (int i = 0; i < 8; i++) b[n++] = (byte) (v >> (8 * i));
            return this;
        }

        Writer i64(long v) { return u64(v); }

        Writer bool(boolean v) { room(1); b[n++] = (byte) (v ? 1 : 0); return this; }

        Writer str(String s) {
            byte[] v = s == null ? new byte[0] : s.getBytes(StandardCharsets.UTF_8);
            int k = Math.min(v.length, MAX_STRING);
            // do not cut a UTF-8 sequence
            while (k > 0 && k < v.length && (v[k] & 0xc0) == 0x80) k--;
            u32(k);
            room(k);
            System.arraycopy(v, 0, b, n, k);
            n += k;
            return this;
        }

        Writer ints(int[] v) {
            int k = v == null ? 0 : Math.min(v.length, MAX_LIST);
            u32(k);
            for (int i = 0; i < k; i++) i64(v[i]);
            return this;
        }
    }

    /** A reply to h: header, status, message. */
    static Writer reply(Header h, int status, String msg) {
        return replyFlags(h, 0, status, msg);
    }

    /** A reply to h with explicit header flags. */
    static Writer replyFlags(Header h, int flags, int status, String msg) {
        Writer w = new Writer();
        w.u16(OP_REPLY).u16(flags).u32(h.token).u32(h.session).u32(h.channel);
        w.u32(status).str(msg);
        return w;
    }

    /** One capability (hw.Capability), decoder side. */
    static final class Cap {
        String codec;
        int accel;
        int[] profiles = new int[0];
        int[] depths = {8};
        int maxW, maxH, minW, minH, maxLevel;
        boolean lowLatency;
    }

    static void writeCap(Writer w, Cap c) {
        w.str(c.codec);
        w.bool(false);               // Encode
        w.i64(c.accel);
        w.bool(c.profiles != null);  // profiles known
        w.ints(c.profiles);
        w.ints(c.depths);
        w.i64(clamp(c.maxW, 0, MAX_DIM));
        w.i64(clamp(c.maxH, 0, MAX_DIM));
        w.i64(clamp(c.minW, 0, MAX_DIM));
        w.i64(clamp(c.minH, 0, MAX_DIM));
        w.bool(false);               // AnySize
        w.i64(clamp(c.maxLevel, 0, 255));
        w.i64(FRAMING_ANNEXB);
        w.bool(false);               // DecodeOrder: MediaCodec returns presentation order
        w.bool(false);               // Interlaced
        w.i64(0);                    // MaxTemporalLayers
        w.bool(false);               // SliceSizeLimit
        w.bool(c.lowLatency);
    }

    /** The probe reply body: one backend. */
    static void writeProbe(Writer w, String name, String err, java.util.List<Cap> caps) {
        w.u32(1);
        w.str(name);
        w.str(err == null ? "" : err);
        int k = Math.min(caps.size(), MAX_CAPS);
        w.u32(k);
        for (int i = 0; i < k; i++) writeCap(w, caps.get(i));
    }

    static int clamp(int v, int lo, int hi) { return Math.max(lo, Math.min(hi, v)); }

    /** OpOpenDecoder request. */
    static final class OpenDecoder {
        String backend, codec;
        int accel, profile, level, depth, width, height, threads, maxW, maxH;
        long maxPixels;
        boolean low, noFilmGrain, skipLoopFilter, lowLatency;
        byte[] config;
        int surfaceID; // 0 = ByteBuffer mode, >0 = render directly to hardware Surface layer
    }

    static OpenDecoder readOpenDecoder(Reader r) {
        return readOpenDecoder(r, false);
    }

    static OpenDecoder readOpenDecoder(Reader r, boolean hasSurface) {
        OpenDecoder o = new OpenDecoder();
        o.backend = r.str();
        o.accel = r.int32(ACCEL_UNKNOWN, ACCEL_SOFTWARE);
        o.codec = r.str();
        o.profile = r.int32(-1, 255);
        o.level = r.int32(-1, 255);
        o.depth = r.int32(0, 16);
        o.width = r.int32(0, MAX_DIM);
        o.height = r.int32(0, MAX_DIM);
        o.low = r.bool();
        o.threads = r.int32(0, 64);
        o.maxW = r.int32(0, MAX_DIM);
        o.maxH = r.int32(0, MAX_DIM);
        o.maxPixels = r.i64(0, MAX_PIXELS);
        o.noFilmGrain = r.bool();
        o.skipLoopFilter = r.bool();
        o.lowLatency = r.bool();
        o.config = r.bytes(MAX_CONFIG);
        if (hasSurface) {
            o.surfaceID = (int) r.u32();
            if (!r.err && o.surfaceID == 0) r.err = true;
        }
        if (!r.err && (!validName(o.backend) || !knownCodec(o.codec))) r.err = true;
        return o;
    }

    /** OpPresent one-way request: release a held surface output buffer. */
    static final class Present {
        long frameID;
        boolean render;
        long delayNs;
    }

    static Present readPresent(Reader r) {
        Present p = new Present();
        p.frameID = r.u64();
        p.render = r.bool();
        p.delayNs = r.dur();
        return p;
    }

    /** OpDecode request. */
    static final class Sample {
        long pts, dur;
        boolean key;
        int len;
    }

    static Sample readSample(Reader r, long chanSize) {
        Sample s = new Sample();
        s.pts = r.dur();
        s.dur = r.dur();
        s.key = r.bool();
        s.len = r.int32(0, Math.min(chanSize, MAX_SAMPLE));
        return s;
    }

    /** One decoded frame in the request's channel (remote.frameDesc) or surface metadata. */
    static final class Frame {
        int width, height, offset;
        long pts, dur;
        long frameID; // non-zero for surface-mode frames
    }

    /** The frames reply body (remote.writeFrames), 8-bit, not shared. */
    static void writeFrames(Writer w, java.util.List<Frame> frames, boolean more) {
        w.u32(frames.size());
        for (Frame f : frames) {
            w.i64(f.width).i64(f.height);
            w.i64(0).i64(0);   // display size: unknown (the browser's wrapper knows the aspect ratio)
            w.i64(8);          // depth
            w.bool(false);     // Shared: in the channel, not the arena
            w.i64(f.offset);
            w.i64(f.pts).i64(f.dur);
            w.i64(0).i64(0).i64(0).bool(false); // colour: unknown (taken from the bitstream by the browser)
        }
        w.bool(more);
    }

    /** Surface-mode frames reply body (FLAG_SURFACE_FRAMES): metadata only, no shm copy. */
    static void writeSurfaceFrames(Writer w, java.util.List<Frame> frames, boolean more) {
        w.u32(frames.size());
        for (Frame f : frames) {
            w.i64(f.width).i64(f.height);
            w.i64(0).i64(0);
            w.i64(f.pts).i64(f.dur);
            w.u64(f.frameID);
        }
        w.bool(more);
    }
}
