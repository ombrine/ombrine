package org.ombrine.browser;

import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.util.ArrayList;
import java.util.Collections;
import java.util.Comparator;
import java.util.HashSet;
import java.util.List;
import java.util.Set;

/**
 * Wire parser and rectangle validation for G_VIDEO_LAYERS (type 117,
 * android/PROTOCOL.md). Pure Java (no Android classes) so it is exercised
 * directly by host JDK unit tests.
 */
final class VideoLayerSpec {
    static final int MAX_LAYERS = 4;
    static final int FLAG_VISIBLE = 1;
    static final int RECORD_BYTES = 11 * 4;
    static final int MIN_COORD = -16384;
    static final int MAX_COORD = 32768;
    static final int MAX_DIM = 16384;

    final int id;
    final int dstX0, dstY0, dstX1, dstY1;
    final int clipX0, clipY0, clipX1, clipY1;
    final boolean visible;
    final int z;

    VideoLayerSpec(int id, int dstX0, int dstY0, int dstX1, int dstY1,
                   int clipX0, int clipY0, int clipX1, int clipY1,
                   boolean visible, int z) {
        this.id = id;
        this.dstX0 = dstX0;
        this.dstY0 = dstY0;
        this.dstX1 = dstX1;
        this.dstY1 = dstY1;
        this.clipX0 = clipX0;
        this.clipY0 = clipY0;
        this.clipX1 = clipX1;
        this.clipY1 = clipY1;
        this.visible = visible;
        this.z = z;
    }

    int dstWidth() { return Math.max(0, dstX1 - dstX0); }
    int dstHeight() { return Math.max(0, dstY1 - dstY0); }
    boolean clipEmpty() { return clipX1 <= clipX0 || clipY1 <= clipY0; }

    /**
     * Parses a G_VIDEO_LAYERS payload and validates every entry.
     * Throws IllegalArgumentException on malformed framing or oversized count.
     */
    static List<VideoLayerSpec> parse(byte[] payload) {
        if (payload == null || payload.length < 4) {
            throw new IllegalArgumentException("short G_VIDEO_LAYERS");
        }
        ByteBuffer b = ByteBuffer.wrap(payload).order(ByteOrder.BIG_ENDIAN);
        int count = b.getInt();
        if (count < 0 || count > MAX_LAYERS) {
            throw new IllegalArgumentException("bad video layer count " + count);
        }
        if (b.remaining() != count * RECORD_BYTES) {
            throw new IllegalArgumentException("bad video layer payload length " + payload.length);
        }
        List<VideoLayerSpec> out = new ArrayList<>(count);
        Set<Integer> seen = new HashSet<>(count * 2);
        for (int i = 0; i < count; i++) {
            int id = b.getInt();
            int dx0 = b.getInt(), dy0 = b.getInt(), dx1 = b.getInt(), dy1 = b.getInt();
            int cx0 = b.getInt(), cy0 = b.getInt(), cx1 = b.getInt(), cy1 = b.getInt();
            int flags = b.getInt();
            int z = b.getInt();
            if (id == 0 || !seen.add(id)) {
                throw new IllegalArgumentException("invalid or duplicate layer id " + id);
            }
            dx0 = clamp(dx0, MIN_COORD, MAX_COORD);
            dy0 = clamp(dy0, MIN_COORD, MAX_COORD);
            dx1 = clamp(dx1, dx0, Math.min(MAX_COORD, dx0 + MAX_DIM));
            dy1 = clamp(dy1, dy0, Math.min(MAX_COORD, dy0 + MAX_DIM));
            cx0 = clamp(cx0, 0, MAX_DIM);
            cy0 = clamp(cy0, 0, MAX_DIM);
            cx1 = clamp(cx1, cx0, MAX_DIM);
            cy1 = clamp(cy1, cy0, MAX_DIM);
            // the clip never reaches outside dst (an empty result: invisible)
            cx0 = clamp(cx0, dx0, dx1);
            cy0 = clamp(cy0, dy0, dy1);
            cx1 = clamp(cx1, cx0, dx1);
            cy1 = clamp(cy1, cy0, dy1);
            boolean vis = (flags & FLAG_VISIBLE) != 0 && dx1 > dx0 && dy1 > dy0 && cx1 > cx0 && cy1 > cy0;
            out.add(new VideoLayerSpec(id, dx0, dy0, dx1, dy1, cx0, cy0, cx1, cy1, vis, z));
        }
        Collections.sort(out, new Comparator<VideoLayerSpec>() {
            @Override public int compare(VideoLayerSpec a, VideoLayerSpec b) {
                int c = Integer.compare(a.z, b.z);
                return c != 0 ? c : Integer.compare(a.id, b.id);
            }
        });
        return out;
    }

    /** Clamps clip bounds to the current surface viewport [0, surfW] x [0, surfH]. */
    VideoLayerSpec clampToViewport(int surfW, int surfH) {
        int vw = clamp(surfW, 0, MAX_DIM);
        int vh = clamp(surfH, 0, MAX_DIM);
        int cx0 = clamp(clipX0, 0, vw);
        int cy0 = clamp(clipY0, 0, vh);
        int cx1 = clamp(clipX1, cx0, vw);
        int cy1 = clamp(clipY1, cy0, vh);
        boolean vis = visible && dstWidth() > 0 && dstHeight() > 0 && cx1 > cx0 && cy1 > cy0;
        return new VideoLayerSpec(id, dstX0, dstY0, dstX1, dstY1, cx0, cy0, cx1, cy1, vis, z);
    }

    static int clamp(int v, int lo, int hi) {
        return v < lo ? lo : (v > hi ? hi : v);
    }
}
