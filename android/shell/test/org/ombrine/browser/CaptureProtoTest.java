package org.ombrine.browser;

import java.nio.ByteBuffer;
import java.nio.ByteOrder;

/**
 * Host JDK unit tests for CaptureProto (audio/video capture framing,
 * YUV_420_888 to I420 packing, Camera2 rotation, size and FPS selection):
 *
 *   javac -d OUT android/shell/src/org/ombrine/browser/CaptureProto.java \
 *                android/shell/test/org/ombrine/browser/CaptureProtoTest.java
 *   java -cp OUT org.ombrine.browser.CaptureProtoTest
 */
public final class CaptureProtoTest {
    private static int failures;

    private static void check(boolean ok, String what) {
        if (!ok) {
            failures++;
            System.out.println("FAIL: " + what);
        }
    }

    public static void main(String[] args) {
        // 1. Audio packet encoding
        float[] samples = {0.25f, -0.5f, 1.0f, 0.0f};
        byte[] pkt = new byte[CaptureProto.HEADER + 8 + samples.length * 4];
        int n = CaptureProto.encodeAudioPacket(987654321L, samples, samples.length, pkt);
        check(n == pkt.length, "audio packet length");
        ByteBuffer b = ByteBuffer.wrap(pkt).order(ByteOrder.LITTLE_ENDIAN);
        check(b.getInt() == CaptureProto.CAP_AUDIO_DATA, "audio type");
        check(b.getInt() == 8 + 16, "audio payload len");
        check(b.getLong() == 987654321L, "audio ts");
        check(b.getFloat() == 0.25f && b.getFloat() == -0.5f, "audio samples");

        // 2. Video header + planar YUV_420_888 with row padding -> tightly packed I420
        int w = 4, h = 4;
        byte[] frame = new byte[CaptureProto.HEADER + CaptureProto.VIDEO_HEADER + CaptureProto.i420Size(w, h)];
        int total = CaptureProto.writeVideoHeader(w, h, 90, 555L, frame);
        check(total == frame.length, "video frame total length");
        // Y plane: rowStride = 6 (2 bytes padding per row), pixelStride = 1
        byte[] yRaw = new byte[6 * 4];
        for (int row = 0; row < 4; row++) {
            for (int col = 0; col < 4; col++) yRaw[row * 6 + col] = (byte) (row * 10 + col);
        }
        // Semi-planar UV (NV12-style): pixelStride = 2, rowStride = 6 (2 bytes padding)
        byte[] uRaw = new byte[6 * 2];
        byte[] vRaw = new byte[6 * 2];
        for (int row = 0; row < 2; row++) {
            for (int col = 0; col < 2; col++) {
                uRaw[row * 6 + col * 2] = (byte) (100 + row * 2 + col);
                vRaw[row * 6 + col * 2] = (byte) (200 + row * 2 + col);
            }
        }
        int off = CaptureProto.HEADER + CaptureProto.VIDEO_HEADER;
        CaptureProto.packYUV420ToI420(
                w, h,
                ByteBuffer.wrap(yRaw), 6, 1,
                ByteBuffer.wrap(uRaw), 6, 2,
                ByteBuffer.wrap(vRaw), 6, 2,
                frame, off);
        check(frame[off] == 0 && frame[off + 3] == 3 && frame[off + 4] == 10 && frame[off + 15] == 33, "Y plane packed");
        check(frame[off + 16] == 100 && frame[off + 19] == 103, "U plane packed");
        check((frame[off + 20] & 0xff) == 200 && (frame[off + 23] & 0xff) == 203, "V plane packed");

        // 3. Rotation calculations (back & front cameras)
        check(CaptureProto.computeRotation(90, false, 0) == 90, "back portrait");
        check(CaptureProto.computeRotation(90, false, 90) == 0, "back landscape");
        check(CaptureProto.computeRotation(270, true, 0) == 270, "front portrait");
        check(CaptureProto.computeRotation(270, true, 90) == 0, "front landscape");

        // 4. Size selection caps above MAX_CAMERA_DIM and picks closest
        int[][] sizes = {{3840, 2160}, {1920, 1080}, {1280, 720}, {640, 480}, {320, 240}};
        int[] best = CaptureProto.pickBestSize(sizes, 640, 480);
        check(best != null && best[0] == 640 && best[1] == 480, "exact 640x480");
        int[] cap = CaptureProto.pickBestSize(sizes, 4000, 3000);
        check(cap != null && cap[0] == 1920 && cap[1] == 1080, "capped at 1920x1080");

        // 5. FPS range selection prefers variable range matching target upper bound
        int[][] fpsRanges = {{15, 15}, {15, 30}, {30, 30}, {15, 60}};
        int[] r30 = CaptureProto.pickBestFpsRange(fpsRanges, 30);
        check(r30 != null && r30[0] == 15 && r30[1] == 30, "variable 15..30 for 30 fps");
        int[] r15 = CaptureProto.pickBestFpsRange(fpsRanges, 15);
        check(r15 != null && r15[0] == 15 && r15[1] == 15, "15..15 for 15 fps");

        // 6. Rejections: bad rotation, oversized dim, truncated buffer
        boolean rejected = false;
        try { CaptureProto.writeVideoHeader(4, 4, 45, 0, frame); } catch (IllegalArgumentException e) { rejected = true; }
        check(rejected, "bad rotation rejected");
        rejected = false;
        try { CaptureProto.i420Size(CaptureProto.MAX_VIDEO_DIM + 1, 4); } catch (IllegalArgumentException e) { rejected = true; }
        check(rejected, "oversized dim rejected");
        rejected = false;
        try {
            CaptureProto.packYUV420ToI420(4, 4, ByteBuffer.wrap(new byte[4]), 4, 1,
                    ByteBuffer.wrap(uRaw), 6, 2, ByteBuffer.wrap(vRaw), 6, 2, frame, off);
        } catch (IllegalArgumentException e) { rejected = true; }
        check(rejected, "short Y buffer rejected");

        if (failures > 0) {
            System.out.println(failures + " failure(s)");
            System.exit(1);
        }
        System.out.println("ok CaptureProtoTest");
    }
}
