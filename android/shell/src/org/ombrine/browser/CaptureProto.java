package org.ombrine.browser;

import java.nio.ByteBuffer;
import java.nio.ByteOrder;

/**
 * Pure-Java protocol helpers for Android camera and microphone capture
 * (android/PROTOCOL.md, "Media capture"). Kept free of Android framework
 * imports so it is host-tested with plain javac/java (CaptureProtoTest).
 */
final class CaptureProto {
    private CaptureProto() {}

    static final int CAP_AUDIO_DATA = 1;
    static final int CAP_VIDEO_FRAME = 2;
    static final int CAP_VIDEO_ACK = 3;

    static final int HEADER = 8;
    static final int VIDEO_HEADER = 24;
    static final int PIX_I420 = 1;

    static final int MAX_AUDIO_PAYLOAD = 1 << 16;
    static final int MAX_VIDEO_DIM = 4096;
    static final int MAX_CAMERA_DIM = 1920;

    static final int FLAG_VOICE = 1;
    static final int PROC_AEC = 1;
    static final int PROC_NS = 2;
    static final int PROC_AGC = 4;

    /** Returns the packed I420 byte count for a w x h frame. */
    static int i420Size(int w, int h) {
        if (w <= 0 || h <= 0 || w > MAX_VIDEO_DIM || h > MAX_VIDEO_DIM) {
            throw new IllegalArgumentException("bad dimensions " + w + "x" + h);
        }
        int cw = (w + 1) / 2;
        int ch = (h + 1) / 2;
        return w * h + 2 * cw * ch;
    }

    /**
     * Encodes one audio capture packet (8-byte stream header + 8-byte
     * timestampNs + count LE float32 samples) into out. Returns bytes written.
     */
    static int encodeAudioPacket(long tsNs, float[] samples, int count, byte[] out) {
        int payload = 8 + count * 4;
        if (count <= 0 || payload > MAX_AUDIO_PAYLOAD || out.length < HEADER + payload) {
            throw new IllegalArgumentException("bad audio packet count " + count);
        }
        ByteBuffer b = ByteBuffer.wrap(out, 0, HEADER + payload).order(ByteOrder.LITTLE_ENDIAN);
        b.putInt(CAP_AUDIO_DATA);
        b.putInt(payload);
        b.putLong(tsNs);
        for (int i = 0; i < count; i++) {
            b.putFloat(samples[i]);
        }
        return HEADER + payload;
    }

    /**
     * Writes the 8-byte stream header + 24-byte video frame header at the
     * start of dst. Caller fills packed I420 bytes starting at HEADER + VIDEO_HEADER.
     */
    static int writeVideoHeader(int w, int h, int rot, long tsNs, byte[] dst) {
        int i420 = i420Size(w, h);
        int payload = VIDEO_HEADER + i420;
        if (rot != 0 && rot != 90 && rot != 180 && rot != 270) {
            throw new IllegalArgumentException("bad rotation " + rot);
        }
        if (dst.length < HEADER + payload) {
            throw new IllegalArgumentException("video buffer too small");
        }
        ByteBuffer b = ByteBuffer.wrap(dst, 0, HEADER + VIDEO_HEADER).order(ByteOrder.LITTLE_ENDIAN);
        b.putInt(CAP_VIDEO_FRAME);
        b.putInt(payload);
        b.putInt(w);
        b.putInt(h);
        b.putInt(rot);
        b.putInt(PIX_I420);
        b.putLong(tsNs);
        return HEADER + payload;
    }

    /**
     * Packs Android ImageFormat.YUV_420_888 planes (arbitrary rowStride and
     * pixelStride, planar or semi-planar) into tightly packed I420 at
     * dst[dstOff..dstOff+i420Size(w,h)).
     */
    static void packYUV420ToI420(
            int w, int h,
            ByteBuffer yBuf, int yRowStride, int yPixStride,
            ByteBuffer uBuf, int uRowStride, int uPixStride,
            ByteBuffer vBuf, int vRowStride, int vPixStride,
            byte[] dst, int dstOff) {
        int cw = (w + 1) / 2;
        int ch = (h + 1) / 2;
        int yLen = w * h;
        int uvLen = cw * ch;
        if (dstOff < 0 || dstOff + yLen + 2 * uvLen > dst.length) {
            throw new IllegalArgumentException("dst overflow");
        }
        copyPlane(yBuf, w, h, yRowStride, yPixStride, dst, dstOff);
        copyPlane(uBuf, cw, ch, uRowStride, uPixStride, dst, dstOff + yLen);
        copyPlane(vBuf, cw, ch, vRowStride, vPixStride, dst, dstOff + yLen + uvLen);
    }

    private static void copyPlane(ByteBuffer src, int w, int h, int rowStride, int pixStride, byte[] dst, int dstOff) {
        if (w <= 0 || h <= 0 || rowStride <= 0 || pixStride <= 0) {
            throw new IllegalArgumentException("bad plane geometry or stride");
        }
        ByteBuffer dup = src.duplicate();
        long lim = dup.limit();
        if (pixStride == 1) {
            for (int y = 0; y < h; y++) {
                long rowPos = (long) y * rowStride;
                if (rowPos < 0 || rowPos + w > lim) {
                    throw new IllegalArgumentException("plane buffer short at row " + y);
                }
                dup.position((int) rowPos);
                dup.get(dst, dstOff + y * w, w);
            }
            return;
        }
        for (int y = 0; y < h; y++) {
            long rowBase = (long) y * rowStride;
            int outBase = dstOff + y * w;
            long lastIdx = rowBase + (long) (w - 1) * pixStride;
            if (rowBase < 0 || lastIdx < 0 || lastIdx >= lim) {
                throw new IllegalArgumentException("plane buffer short at row " + y);
            }
            for (int x = 0; x < w; x++) {
                dst[outBase + x] = dup.get((int) (rowBase + (long) x * pixStride));
            }
        }
    }

    /**
     * Clockwise rotation (0, 90, 180, 270) needed to orient a Camera2 sensor
     * frame upright for the current display rotation (0, 90, 180, 270).
     */
    static int computeRotation(int sensorOrientation, boolean front, int displayDegrees) {
        int s = ((sensorOrientation % 360) + 360) % 360;
        int d = ((displayDegrees % 360) + 360) % 360;
        int r = front ? (s + d) % 360 : (s - d + 360) % 360;
        r = ((r + 45) / 90 * 90) % 360;
        return r;
    }

    /**
     * Picks the best supported Camera2 size (each entry is {w, h}) closest
     * to wantW x wantH, capping dimensions at MAX_CAMERA_DIM. Returns null
     * if no valid size exists.
     */
    static int[] pickBestSize(int[][] sizes, int wantW, int wantH) {
        if (sizes == null || sizes.length == 0) return null;
        int tw = Math.max(1, Math.min(wantW, MAX_CAMERA_DIM));
        int th = Math.max(1, Math.min(wantH, MAX_CAMERA_DIM));
        int[] best = null;
        double bestScore = Double.POSITIVE_INFINITY;
        for (int[] sz : sizes) {
            if (sz == null || sz.length < 2) continue;
            int w = sz[0], h = sz[1];
            if (w <= 0 || h <= 0 || w > MAX_CAMERA_DIM || h > MAX_CAMERA_DIM) continue;
            double score = Math.abs((double) (w - tw)) / tw + Math.abs((double) (h - th)) / th;
            // Slight preference for sizes >= requested over much smaller ones.
            if (w < tw || h < th) score += 0.05;
            if (score < bestScore) {
                bestScore = score;
                best = new int[]{w, h};
            }
        }
        return best;
    }

    /**
     * Picks the best supported Camera2 AE FPS range (each entry is {lo, hi})
     * for wantFPS, preferring variable ranges whose upper bound matches wantFPS
     * so exposure stays bright in low light. Returns null if ranges is empty.
     */
    static int[] pickBestFpsRange(int[][] ranges, int wantFPS) {
        if (ranges == null || ranges.length == 0) return null;
        int target = Math.max(1, Math.min(wantFPS, 60));
        int[] best = null;
        int bestScore = Integer.MAX_VALUE;
        for (int[] r : ranges) {
            if (r == null || r.length < 2) continue;
            int lo = r[0], hi = r[1];
            if (lo <= 0 || hi < lo || hi > 120) continue;
            int diffHi = Math.abs(hi - target);
            // Prefer ranges whose lower bound is <= 15 (allows low-light exposure)
            // and whose upper bound does not exceed target unnecessarily.
            int penalty = diffHi * 100 + (hi > target ? 10 : 0) + (lo > target / 2 ? lo : 0);
            if (penalty < bestScore) {
                bestScore = penalty;
                best = new int[]{lo, hi};
            }
        }
        return best;
    }

    /**
     * Resolves a browser camera device ID ("android:cam:<id>", or empty for
     * default front-then-first) against the available Camera2 IDs. Any
     * non-empty ID that does not match an available "android:cam:<id>"
     * returns null (Wire.NOT_FOUND) rather than silently falling back.
     */
    static String resolveCameraId(String[] ids, boolean[] isFront, String devId) {
        if (ids == null || ids.length == 0) return null;
        if (devId != null && !devId.isEmpty()) {
            if (!devId.startsWith("android:cam:")) return null;
            String want = devId.substring("android:cam:".length());
            if (want.isEmpty()) return null;
            for (String id : ids) {
                if (want.equals(id)) return id;
            }
            return null;
        }
        if (isFront != null) {
            int n = Math.min(ids.length, isFront.length);
            for (int i = 0; i < n; i++) {
                if (isFront[i]) return ids[i];
            }
        }
        return ids[0];
    }

    /**
     * Validates an 8-byte little-endian CAP_VIDEO_ACK header from the
     * browser (type == CAP_VIDEO_ACK && payloadLen == 0).
     */
    static boolean isValidVideoAck(byte[] hdr) {
        if (hdr == null || hdr.length < HEADER) return false;
        ByteBuffer b = ByteBuffer.wrap(hdr, 0, HEADER).order(ByteOrder.LITTLE_ENDIAN);
        return b.getInt() == CAP_VIDEO_ACK && b.getInt() == 0;
    }
}
