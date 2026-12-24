package org.ombrine.browser;

import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.util.List;

/**
 * Host JDK unit tests for VideoLayerSpec and MediaProto surface-mode ops.
 *
 *   javac -d OUT android/shell/src/org/ombrine/browser/VideoLayerSpec.java \
 *                android/shell/src/org/ombrine/browser/MediaProto.java \
 *                android/shell/test/org/ombrine/browser/VideoLayerProtoTest.java
 *   java -cp OUT org.ombrine.browser.VideoLayerProtoTest
 */
public final class VideoLayerProtoTest {
    private static int failures;

    private static void check(boolean ok, String what) {
        if (!ok) {
            failures++;
            System.out.println("FAIL: " + what);
        }
    }

    private static byte[] encodeLayers(int count, int[][] recs) {
        ByteBuffer b = ByteBuffer.allocate(4 + recs.length * VideoLayerSpec.RECORD_BYTES)
                .order(ByteOrder.BIG_ENDIAN);
        b.putInt(count);
        for (int[] r : recs) {
            for (int v : r) b.putInt(v);
        }
        return b.array();
    }

    private static void expectBad(byte[] payload, String what) {
        try {
            VideoLayerSpec.parse(payload);
            check(false, "expected rejection: " + what);
        } catch (IllegalArgumentException e) {
            // expected
        }
    }

    public static void main(String[] args) {
        // 1. Empty layer list
        List<VideoLayerSpec> empty = VideoLayerSpec.parse(encodeLayers(0, new int[0][]));
        check(empty.isEmpty(), "empty layer list");

        // 2. Two layers sorted by z-order, valid rects
        byte[] two = encodeLayers(2, new int[][]{
                {2, 10, 20, 410, 220, 10, 20, 410, 220, VideoLayerSpec.FLAG_VISIBLE, 5},
                {1, -50, 100, 950, 700, 0, 150, 950, 700, VideoLayerSpec.FLAG_VISIBLE, 1},
        });
        List<VideoLayerSpec> parsed = VideoLayerSpec.parse(two);
        check(parsed.size() == 2, "two layers parsed");
        check(parsed.get(0).id == 1 && parsed.get(1).id == 2, "sorted by z-order");
        check(parsed.get(0).dstX0 == -50 && parsed.get(0).dstWidth() == 1000, "negative dstX0 preserved");
        check(parsed.get(0).visible, "layer 1 visible");

        // 3. Viewport clamping
        VideoLayerSpec clamped = parsed.get(0).clampToViewport(500, 600);
        check(clamped.clipX0 == 0 && clamped.clipY0 == 150 && clamped.clipX1 == 500 && clamped.clipY1 == 600,
                "clamped to viewport");
        check(clamped.visible, "still visible after clamp");
        VideoLayerSpec off = parsed.get(0).clampToViewport(500, 100);
        check(!off.visible && off.clipEmpty(), "clipped outside viewport becomes invisible");

        // 4. Huge/inverted coordinates are clamped safely
        byte[] wild = encodeLayers(1, new int[][]{
                {7, -999999, 999999, -100, -200, -50, -50, 999999, 999999, VideoLayerSpec.FLAG_VISIBLE, 0},
        });
        List<VideoLayerSpec> wildRes = VideoLayerSpec.parse(wild);
        check(wildRes.size() == 1, "wild parsed");
        check(wildRes.get(0).dstX0 == VideoLayerSpec.MIN_COORD, "dstX0 clamped");
        check(wildRes.get(0).dstY1 == wildRes.get(0).dstY0, "inverted dstY clamped to empty");
        check(!wildRes.get(0).visible, "empty dst forces invisible");

        // 4b. The clip is confined to dst; a clip outside dst hides the layer
        List<VideoLayerSpec> inDst = VideoLayerSpec.parse(encodeLayers(2, new int[][]{
                {8, 100, 100, 200, 200, 0, 0, 150, 500, VideoLayerSpec.FLAG_VISIBLE, 0},
                {9, 100, 100, 200, 200, 300, 300, 400, 400, VideoLayerSpec.FLAG_VISIBLE, 1},
        }));
        VideoLayerSpec a = inDst.get(0), b = inDst.get(1);
        check(a.clipX0 == 100 && a.clipY0 == 100 && a.clipX1 == 150 && a.clipY1 == 200 && a.visible,
                "clip intersected with dst");
        check(!b.visible && b.clipEmpty(), "clip outside dst becomes invisible");

        // 5. Rejections: > 4 layers, id == 0, duplicate id, truncated payload
        expectBad(new byte[2], "short payload");
        expectBad(encodeLayers(5, new int[5][11]), "count > MAX_LAYERS");
        expectBad(encodeLayers(-1, new int[0][]), "negative count");
        expectBad(encodeLayers(1, new int[][]{{0, 0, 0, 10, 10, 0, 0, 10, 10, 1, 0}}), "id == 0");
        expectBad(encodeLayers(2, new int[][]{
                {3, 0, 0, 10, 10, 0, 0, 10, 10, 1, 0},
                {3, 0, 0, 10, 10, 0, 0, 10, 10, 1, 1},
        }), "duplicate id");
        expectBad(encodeLayers(2, new int[][]{{1, 0, 0, 10, 10, 0, 0, 10, 10, 1, 0}}), "length mismatch");

        // 6. MediaProto OP_OPEN_DECODER with FLAG_SURFACE and OP_PRESENT
        MediaProto.Writer w = new MediaProto.Writer();
        w.str("mediacodec").i64(MediaProto.ACCEL_HARDWARE).str("h264")
                .i64(100).i64(40).i64(8).i64(1920).i64(1080).bool(false)
                .i64(2).i64(1920).i64(1080).i64(1920L * 1080).bool(false).bool(false).bool(false)
                .u32(0) // empty config
                .u32(42); // surfaceID
        MediaProto.Reader r = new MediaProto.Reader(w.b, 0, w.n);
        MediaProto.OpenDecoder od = MediaProto.readOpenDecoder(r, true);
        check(r.done() && od.surfaceID == 42 && "h264".equals(od.codec), "openDecoder with surfaceID");

        MediaProto.Writer pw = new MediaProto.Writer();
        pw.u64(99L).bool(true).i64(16_666_666L);
        MediaProto.Reader pr = new MediaProto.Reader(pw.b, 0, pw.n);
        MediaProto.Present pres = MediaProto.readPresent(pr);
        check(pr.done() && pres.frameID == 99L && pres.render && pres.delayNs == 16_666_666L, "readPresent");

        if (failures > 0) {
            System.out.println(failures + " failure(s)");
            System.exit(1);
        }
        System.out.println("ok VideoLayerProtoTest");
    }
}
