package org.ombrine.browser;

import java.nio.ByteBuffer;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.concurrent.atomic.AtomicLong;

import android.graphics.ImageFormat;
import android.graphics.Rect;
import android.media.Image;
import android.media.ImageReader;
import android.media.MediaCodec;
import android.media.MediaCodecInfo;
import android.media.MediaCodecList;
import android.media.MediaFormat;
import android.os.Build;
import android.os.Handler;
import android.os.HandlerThread;
import android.util.Log;
import android.util.Range;
import android.view.Surface;

/**
 * The media service's decoder backend: Android's MediaCodec in either:
 * - ByteBuffer mode (surfaceID == 0): flexible YUV 4:2:0 output images are
 *   copied, cropped, into the request's shared memory channel as packed I420.
 * - Surface mode (surfaceID > 0): MediaCodec decodes directly to the shell's
 *   hardware video SurfaceView Surface (passed over Binder via TX_SURFACE),
 *   returning only frame metadata; Go schedules presentation with OpPresent
 *   which calls releaseOutputBuffer(idx, System.nanoTime() + delayNs).
 */
final class MediaCodecs implements MediaServer.Backend {
    static final String NAME = "mediacodec";
    private static final String TAG = "ombrine-media";

    /** Our codec names and their MIME types. */
    private static final String[][] TYPES = {
            {MediaProto.H264, MediaFormat.MIMETYPE_VIDEO_AVC},
            {MediaProto.HEVC, MediaFormat.MIMETYPE_VIDEO_HEVC},
            {MediaProto.VP9, MediaFormat.MIMETYPE_VIDEO_VP9},
            {MediaProto.AV1, MediaFormat.MIMETYPE_VIDEO_AV1},
            {MediaProto.VP8, MediaFormat.MIMETYPE_VIDEO_VP8},
    };

    private static final int FLEX_YUV = MediaCodecInfo.CodecCapabilities.COLOR_FormatYUV420Flexible;

    /**
     * Tracks hardware Surfaces sent by the shell (layerID -> Surface) and
     * active Surface-mode decoders bound to each layerID. Supplies a 1x1
     * draining dummy Surface when a SurfaceView is temporarily destroyed
     * (e.g. background audio playback while Activity is stopped).
     */
    static final class SurfaceRegistry {
        private final Map<Integer, Surface> surfaces = new HashMap<>();
        private final Map<Integer, Dec> decs = new HashMap<>();
        private ImageReader dummyReader;
        private Surface dummySurface;
        private HandlerThread dummyThread;

        private final AtomicLong rendered = new AtomicLong();
        private final AtomicLong dropped = new AtomicLong();
        private final Object statLock = new Object();
        private long winStartNs;
        private long winFrames;
        private double lastFps;

        void set(int layerID, Surface s) {
            Surface old;
            Dec d;
            synchronized (this) {
                if (s != null && s.isValid()) {
                    old = surfaces.put(layerID, s);
                } else {
                    old = surfaces.remove(layerID);
                    if (s != null) {
                        try { s.release(); } catch (RuntimeException ignored) { }
                    }
                    s = null;
                }
                d = decs.get(layerID);
                notifyAll();
            }
            if (d != null) {
                d.onSurfaceChanged(s);
            }
            if (old != null && old != s) {
                try { old.release(); } catch (RuntimeException ignored) { }
            }
        }

        synchronized void register(int layerID, Dec d) {
            if (layerID != 0 && d != null) decs.put(layerID, d);
        }

        synchronized void unregister(int layerID, Dec d) {
            if (layerID != 0 && decs.get(layerID) == d) decs.remove(layerID);
        }

        Surface waitForSurface(int layerID, long waitMs) {
            long deadline = System.nanoTime() + waitMs * 1_000_000L;
            synchronized (this) {
                while (true) {
                    Surface s = surfaces.get(layerID);
                    if (s != null && s.isValid()) return s;
                    long leftMs = (deadline - System.nanoTime()) / 1_000_000L;
                    if (leftMs <= 0) break;
                    try { wait(Math.min(leftMs, 25)); } catch (InterruptedException e) { break; }
                }
            }
            return dummySurface();
        }

        synchronized Surface dummySurface() {
            if (dummySurface != null && dummySurface.isValid()) return dummySurface;
            if (dummyThread == null) {
                dummyThread = new HandlerThread("media-dummy");
                dummyThread.start();
            }
            Handler h = new Handler(dummyThread.getLooper());
            dummyReader = ImageReader.newInstance(1, 1, ImageFormat.PRIVATE, 2);
            dummyReader.setOnImageAvailableListener(new ImageReader.OnImageAvailableListener() {
                @Override public void onImageAvailable(ImageReader r) {
                    try {
                        Image im = r.acquireLatestImage();
                        if (im != null) im.close();
                    } catch (RuntimeException ignored) { }
                }
            }, h);
            dummySurface = dummyReader.getSurface();
            return dummySurface;
        }

        void noteRendered() {
            long total = rendered.incrementAndGet();
            long now = System.nanoTime();
            synchronized (statLock) {
                if (winStartNs == 0) winStartNs = now;
                winFrames++;
                long dt = now - winStartNs;
                if (dt >= 5_000_000_000L) {
                    lastFps = winFrames * 1e9 / dt;
                    Log.i(TAG, String.format(Locale.ROOT,
                            "hw video: %.1f fps (rendered=%d dropped=%d)", lastFps, total, dropped.get()));
                    winStartNs = now;
                    winFrames = 0;
                }
            }
        }

        void noteDropped() { dropped.incrementAndGet(); }

        String stats() {
            int ns, nd;
            synchronized (this) {
                ns = surfaces.size();
                nd = decs.size();
            }
            double fps;
            synchronized (statLock) {
                long now = System.nanoTime();
                if (winStartNs != 0 && winFrames > 0 && now - winStartNs >= 500_000_000L) {
                    fps = winFrames * 1e9 / (now - winStartNs);
                } else {
                    fps = lastFps;
                }
            }
            return String.format(Locale.ROOT,
                    "hw_rendered=%d hw_dropped=%d hw_fps=%.1f surfaces=%d surface_decoders=%d",
                    rendered.get(), dropped.get(), fps, ns, nd);
        }

        synchronized void closeAll() {
            for (Surface s : surfaces.values()) {
                try { s.release(); } catch (RuntimeException ignored) { }
            }
            surfaces.clear();
            decs.clear();
            if (dummyReader != null) {
                try { dummyReader.close(); } catch (RuntimeException ignored) { }
                dummyReader = null;
                dummySurface = null;
            }
            if (dummyThread != null) {
                dummyThread.quitSafely();
                dummyThread = null;
            }
        }
    }

    /** A decoder the probe found. */
    private static final class Entry {
        String codec, mime, name;
        int accel;
        MediaCodecInfo.CodecCapabilities cc;
        MediaCodecInfo.VideoCapabilities vc;
    }

    private final SurfaceRegistry registry;
    private final List<Entry> entries = new ArrayList<>();
    /**
     * Decoders whose first input failed (e.g. the emulator's goldfish
     * decoders in buffer mode: SELinux keeps their vendor service from
     * mapping this app's buffer pool); not offered again in this process.
     */
    private static final java.util.Set<String> broken = java.util.Collections.synchronizedSet(new java.util.HashSet<String>());
    private boolean probed;

    MediaCodecs() { this(new SurfaceRegistry()); }
    MediaCodecs(SurfaceRegistry registry) { this.registry = registry != null ? registry : new SurfaceRegistry(); }

    @Override public String name() { return NAME; }

    @Override public synchronized List<MediaProto.Cap> probe() {
        if (!probed) {
            probed = true;
            scan();
        }
        // one capability per (codec, acceleration), merged over decoders
        Map<String, MediaProto.Cap> merged = new LinkedHashMap<>();
        Map<String, List<Integer>> prof = new LinkedHashMap<>();
        for (Entry e : entries) {
            String k = e.codec + "/" + e.accel;
            MediaProto.Cap c = merged.get(k);
            if (c == null) {
                c = new MediaProto.Cap();
                c.codec = e.codec;
                c.accel = e.accel;
                c.minW = Integer.MAX_VALUE;
                c.minH = Integer.MAX_VALUE;
                merged.put(k, c);
                prof.put(k, new ArrayList<Integer>());
            }
            Range<Integer> ws = e.vc.getSupportedWidths(), hs = e.vc.getSupportedHeights();
            c.maxW = Math.max(c.maxW, ws.getUpper());
            c.maxH = Math.max(c.maxH, hs.getUpper());
            c.minW = Math.min(c.minW, ws.getLower());
            c.minH = Math.min(c.minH, hs.getLower());
            List<Integer> pl = prof.get(k);
            MediaCodecInfo.CodecCapabilities cc = e.cc;
            for (MediaCodecInfo.CodecProfileLevel p : cc.profileLevels) {
                int idc = profileIdc(e.codec, p.profile);
                if (idc >= 0 && !pl.contains(idc) && pl.size() < MediaProto.MAX_LIST) pl.add(idc);
                c.maxLevel = Math.max(c.maxLevel, levelIdc(e.codec, p.level));
            }
            if (cc.isFeatureSupported(MediaCodecInfo.CodecCapabilities.FEATURE_LowLatency)) c.lowLatency = true;
        }
        List<MediaProto.Cap> out = new ArrayList<>();
        for (Map.Entry<String, MediaProto.Cap> m : merged.entrySet()) {
            MediaProto.Cap c = m.getValue();
            List<Integer> pl = prof.get(m.getKey());
            if (pl.isEmpty()) {
                // nothing 8-bit 4:2:0 listed: VP8 has no profiles; others
                // are skipped
                if (!MediaProto.VP8.equals(c.codec)) continue;
                c.profiles = null;
            } else {
                c.profiles = new int[pl.size()];
                for (int i = 0; i < pl.size(); i++) c.profiles[i] = pl.get(i);
            }
            if (c.minW == Integer.MAX_VALUE) c.minW = 0;
            if (c.minH == Integer.MAX_VALUE) c.minH = 0;
            out.add(c);
            Log.i(TAG, "decoder " + c.codec + " " + (c.accel == MediaProto.ACCEL_HARDWARE ? "hardware" : "software")
                    + " up to " + c.maxW + "x" + c.maxH + " level " + c.maxLevel + " profiles " + java.util.Arrays.toString(c.profiles));
        }
        return out;
    }

    private void scan() {
        MediaCodecInfo[] infos = new MediaCodecList(MediaCodecList.REGULAR_CODECS).getCodecInfos();
        for (MediaCodecInfo info : infos) {
            if (info.isEncoder() || info.isAlias()) continue;
            for (String type : info.getSupportedTypes()) {
                String codec = null;
                for (String[] t : TYPES) if (t[1].equalsIgnoreCase(type)) codec = t[0];
                if (codec == null) continue;
                MediaCodecInfo.CodecCapabilities cc;
                try {
                    cc = info.getCapabilitiesForType(type);
                } catch (RuntimeException e) {
                    continue;
                }
                MediaCodecInfo.VideoCapabilities vc = cc.getVideoCapabilities();
                if (vc == null) continue;
                boolean flex = false;
                for (int f : cc.colorFormats) flex |= f == FLEX_YUV;
                if (!flex) continue;
                Entry e = new Entry();
                e.codec = codec;
                e.mime = type;
                e.name = info.getName();
                e.accel = info.isHardwareAccelerated() ? MediaProto.ACCEL_HARDWARE : MediaProto.ACCEL_SOFTWARE;
                e.cc = cc;
                e.vc = vc;
                Log.i(TAG, "found " + e.name + " (" + codec + ", " + (e.accel == MediaProto.ACCEL_HARDWARE ? "hardware" : "software") + ")");
                if (entries.size() < 4 * MediaProto.MAX_CAPS) entries.add(e);
            }
        }
    }

    /** The bitstream's profile number for an 8-bit 4:2:0 MediaCodec profile, or -1. */
    static int profileIdc(String codec, int p) {
        switch (codec) {
            case MediaProto.H264:
                switch (p) {
                    case MediaCodecInfo.CodecProfileLevel.AVCProfileBaseline:
                    case MediaCodecInfo.CodecProfileLevel.AVCProfileConstrainedBaseline: return 66;
                    case MediaCodecInfo.CodecProfileLevel.AVCProfileMain: return 77;
                    case MediaCodecInfo.CodecProfileLevel.AVCProfileExtended: return 88;
                    case MediaCodecInfo.CodecProfileLevel.AVCProfileHigh:
                    case MediaCodecInfo.CodecProfileLevel.AVCProfileConstrainedHigh: return 100;
                }
                return -1;
            case MediaProto.HEVC:
                return p == MediaCodecInfo.CodecProfileLevel.HEVCProfileMain ? 1 : -1;
            case MediaProto.VP9:
                return p == MediaCodecInfo.CodecProfileLevel.VP9Profile0 ? 0 : -1;
            case MediaProto.AV1:
                return p == MediaCodecInfo.CodecProfileLevel.AV1ProfileMain8 ? 0 : -1;
        }
        return -1;
    }

    /** The bitstream's level number (H.264 level_idc, HEVC general_level_idc), 0 if unknown. */
    static int levelIdc(String codec, int l) {
        if (MediaProto.H264.equals(codec)) {
            int[][] m = {{0x1, 10}, {0x2, 9}, {0x4, 11}, {0x8, 12}, {0x10, 13}, {0x20, 20}, {0x40, 21},
                    {0x80, 22}, {0x100, 30}, {0x200, 31}, {0x400, 32}, {0x800, 40}, {0x1000, 41},
                    {0x2000, 42}, {0x4000, 50}, {0x8000, 51}, {0x10000, 52}, {0x20000, 60},
                    {0x40000, 61}, {0x80000, 62}};
            for (int[] e : m) if (e[0] == l) return e[1];
            return 0;
        }
        if (MediaProto.HEVC.equals(codec)) {
            // main and high tier levels alternate bits: 1 = Main1, 2 = High1, 4 = Main2, ...
            int[] idc = {30, 60, 63, 90, 93, 120, 123, 150, 153, 156, 180, 183, 186};
            for (int i = 0; i < idc.length; i++) {
                if (l == 1 << (2 * i) || l == 1 << (2 * i + 1)) return idc[i];
            }
        }
        return 0;
    }

    @Override public MediaServer.Decoder open(MediaProto.OpenDecoder o) throws MediaServer.Fail {
        synchronized (this) {
            if (!probed) {
                probed = true;
                scan();
            }
        }
        String mime = null;
        for (String[] t : TYPES) if (t[0].equals(o.codec)) mime = t[1];
        if (mime == null || o.depth > 8) throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "codec " + o.codec + " " + o.depth + "-bit");
        int w = o.width > 0 ? o.width : 1280, h = o.height > 0 ? o.height : 720;
        Entry pick = null;
        synchronized (this) {
            for (Entry e : entries) {
                if (!e.codec.equals(o.codec)) continue;
                if (o.accel != MediaProto.ACCEL_UNKNOWN && e.accel != o.accel) continue;
                if (o.width > 0 && o.height > 0 && !e.vc.isSizeSupported(o.width, o.height)) continue;
                if (broken.contains(e.name)) continue;
                pick = e;
                break;
            }
        }
        if (pick == null) throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "no " + o.codec + " decoder for " + w + "x" + h);
        Log.i(TAG, "opening " + pick.name + " for " + o.codec + " " + w + "x" + h
                + (o.surfaceID != 0 ? " (surface layer " + o.surfaceID + ")" : " (buffer mode)"));
        return new Dec(registry, pick.name, mime, w, h, o.low, o.surfaceID);
    }

    /** One MediaCodec decoder (ByteBuffer or direct-to-Surface mode). */
    private static final class Dec implements MediaServer.Decoder {
        private static final long INPUT_WAIT_MS = 1000, EOS_WAIT_MS = 1500;
        private static final int MAX_PTS = 256;
        private static final int MAX_HELD_SURFACE = 8;
        private static final long MAX_DELAY_NS = 1_000_000_000L;

        private final SurfaceRegistry registry;
        private final String name, mime;
        private final int w, h;
        private final boolean low;
        /** NAL header layout: 4 H.264, 5 HEVC, 0 not Annex B */
        private final int nals;

        /** Serializes short non-blocking MediaCodec calls with present() and onSurfaceChanged(). */
        private final Object codecOpLock = new Object();
        private volatile int layerID;
        private boolean configuredSurface;
        private MediaCodec codec;
        private final MediaCodec.BufferInfo info = new MediaCodec.BufferInfo();
        private MediaFormat outFormat;
        /** ByteBuffer mode: an output buffer that did not fit the last reply (-1: none) */
        private int held = -1;
        private final MediaCodec.BufferInfo heldInfo = new MediaCodec.BufferInfo();
        /** Surface mode: frameID -> MediaCodec output buffer index awaiting OpPresent */
        private final LinkedHashMap<Long, Integer> heldBufs = new LinkedHashMap<>();
        private long nextFrameID;

        private boolean eosSent, eosSeen, draining;
        /** microsecond PTS -> exact nanosecond PTS and duration of queued samples */
        private final LinkedHashMap<Long, long[]> pts = new LinkedHashMap<Long, long[]>() {
            @Override protected boolean removeEldestEntry(Map.Entry<Long, long[]> e) { return size() > MAX_PTS; }
        };

        Dec(SurfaceRegistry registry, String name, String mime, int w, int h, boolean low, int layerID) throws MediaServer.Fail {
            this.registry = registry;
            this.name = name;
            this.mime = mime;
            this.w = w;
            this.h = h;
            this.low = low;
            this.layerID = layerID;
            this.nals = MediaFormat.MIMETYPE_VIDEO_AVC.equals(mime) ? 4 : MediaFormat.MIMETYPE_VIDEO_HEVC.equals(mime) ? 5 : 0;
            if (layerID != 0) registry.register(layerID, this);
            try {
                start(layerID != 0 ? registry.waitForSurface(layerID, 150) : null);
            } catch (Exception e) {
                close();
                throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, name + ": " + e);
            }
        }

        private MediaFormat buildFormat(boolean surfaceMode) {
            MediaFormat f = MediaFormat.createVideoFormat(mime, w, h);
            if (!surfaceMode) {
                f.setInteger(MediaFormat.KEY_COLOR_FORMAT, FLEX_YUV);
            }
            long in = Math.max(2L << 20, (long) w * h);
            f.setInteger(MediaFormat.KEY_MAX_INPUT_SIZE, (int) Math.min(in, 16L << 20));
            if (low && Build.VERSION.SDK_INT >= 30) f.setInteger(MediaFormat.KEY_LOW_LATENCY, 1);
            return f;
        }

        private void start(Surface s) throws Exception {
            synchronized (codecOpLock) {
                startLocked(s);
            }
        }

        private void startLocked(Surface s) throws Exception {
            boolean surfaceMode = layerID != 0;
            Surface target = surfaceMode ? (s != null && s.isValid() ? s : registry.dummySurface()) : null;
            codec = MediaCodec.createByCodecName(name);
            codec.configure(buildFormat(surfaceMode), target, null, 0);
            configuredSurface = surfaceMode;
            codec.start();
            outFormat = null;
        }

        void onSurfaceChanged(Surface s) {
            if (layerID == 0) return;
            Surface target = (s != null && s.isValid()) ? s : registry.dummySurface();
            synchronized (codecOpLock) {
                if (codec == null || layerID == 0 || !configuredSurface) return;
                try {
                    codec.setOutputSurface(target);
                } catch (Exception e) {
                    Log.w(TAG, "setOutputSurface failed, recovering: " + e);
                    recoverLocked(target);
                }
            }
        }

        @Override public void setSurfaceLayer(int newLayerID) throws MediaServer.Fail {
            int oldLayer = this.layerID;
            if (newLayerID == oldLayer) return;
            if (oldLayer != 0) registry.unregister(oldLayer, this);
            this.layerID = newLayerID;
            if (newLayerID != 0) registry.register(newLayerID, this);
            Surface target = newLayerID != 0 ? registry.waitForSurface(newLayerID, 150) : null;
            Log.i(TAG, "switching " + name + " layer " + oldLayer + " -> " + newLayerID);
            synchronized (codecOpLock) {
                releaseHeldSurfaceLocked();
                recoverLocked(target);
                if (codec == null) {
                    throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "failed to switch surface mode");
                }
            }
        }

        @Override public void present(long frameID, boolean render, long delayNs) {
            synchronized (codecOpLock) {
                Integer idx = heldBufs.remove(frameID);
                if (idx == null || codec == null) return;
                try {
                    if (!render) {
                        codec.releaseOutputBuffer(idx, false);
                        registry.noteDropped();
                    } else if (delayNs <= 0) {
                        codec.releaseOutputBuffer(idx, true);
                        registry.noteRendered();
                    } else {
                        long clamped = Math.min(delayNs, MAX_DELAY_NS);
                        codec.releaseOutputBuffer(idx, System.nanoTime() + clamped);
                        registry.noteRendered();
                    }
                } catch (RuntimeException e) {
                    Log.w(TAG, "releaseOutputBuffer(" + idx + "): " + e);
                }
                codecOpLock.notifyAll();
            }
        }

        private void releaseHeldSurfaceLocked() {
            if (heldBufs.isEmpty()) return;
            if (codec != null) {
                for (Integer idx : heldBufs.values()) {
                    try { codec.releaseOutputBuffer(idx, false); } catch (RuntimeException ignored) { }
                }
            }
            heldBufs.clear();
            codecOpLock.notifyAll();
        }

        @Override public void decode(ByteBuffer chan, MediaProto.Sample s, MediaServer.Out out) throws MediaServer.Fail {
            if (codec == null) throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "decoder lost");
            if (layerID != 0) out.surface = true;
            if (draining) {
                // a drain left frames pending and the browser moved on: drop them
                flushCodec();
            }
            placeHeld(out);
            long us = Math.floorDiv(s.pts, 1000L);
            // H.264/HEVC: parameter sets in front of the first slice go to
            // the codec as a codec-config buffer when they change (some
            // decoders, the emulator's among them, reject them in band),
            // the rest as the frame
            int[] segs = nals != 0 ? split(chan, s.len) : null;
            int frameLen = s.len;
            try {
                if (segs != null) {
                    frameLen = segs[0];
                    if (segs[1] > 0 && !sameConfig(chan, segs)) queueConfig(chan, segs, us, out);
                    if (frameLen == 0) {
                        collect(out, 0, false);
                        return;
                    }
                }
                int idx = inputBuffer(out);
                synchronized (codecOpLock) {
                    if (codec == null) throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "decoder lost");
                    ByteBuffer ib = codec.getInputBuffer(idx);
                    if (ib == null || frameLen > ib.capacity()) {
                        codec.queueInputBuffer(idx, 0, 0, 0, 0);
                        throw new MediaServer.Fail(MediaProto.ST_TOO_LARGE, "access unit of " + s.len + " bytes");
                    }
                    ib.clear();
                    if (segs == null) {
                        put(ib, chan, 0, s.len);
                    } else {
                        for (int i = 0; i < segs[2]; i++) {
                            int a = segs[3 + 3 * i], b = segs[4 + 3 * i];
                            if (segs[5 + 3 * i] == 0) put(ib, chan, a, b);
                        }
                        put(ib, chan, segs[3 + 3 * segs[2]], s.len);
                    }
                    pts.put(us, new long[]{s.pts, s.dur});
                    codec.queueInputBuffer(idx, 0, frameLen, us, s.key ? MediaCodec.BUFFER_FLAG_KEY_FRAME : 0);
                    queued = true;
                }
            } catch (MediaCodec.CodecException e) {
                if (!queued && layerID == 0) broken.add(name);
                recover();
                throw new MediaServer.Fail(MediaProto.ST_CORRUPT, e.getDiagnosticInfo());
            }
            collect(out, low ? 20_000 : 2_000, false);
        }

        private static void put(ByteBuffer dst, ByteBuffer chan, int a, int b) {
            ByteBuffer src = chan.duplicate();
            src.limit(b);
            src.position(a);
            dst.put(src);
        }

        /** How far split looks for the first slice. */
        private static final int MAX_PREFIX = 1 << 20, MAX_PREFIX_NALS = 64;

        /**
         * Splits an Annex B access unit at its first slice: the NAL units
         * before it, each marked as a parameter set or not, then the start
         * of the slice. Returns {frame length, config length, n, then n x
         * {start, end, isParam}, then the first slice's start}, or null when
         * the layout is unusual (the unit is then sent whole).
         */
        private int[] split(ByteBuffer b, int len) {
            int lim = Math.min(len, MAX_PREFIX);
            int[] r = new int[3 + 3 * MAX_PREFIX_NALS + 1];
            int n = 0, cur = -1, curType = -1, cfg = 0, frame = 0;
            for (int i = 0; i + 3 <= lim; i++) {
                if (b.get(i) != 0 || b.get(i + 1) != 0 || b.get(i + 2) != 1) continue;
                int start = i > 0 && b.get(i - 1) == 0 ? i - 1 : i; // 4-byte start code
                if (i + 3 >= len) return null;
                if (cur >= 0) {
                    if (n >= MAX_PREFIX_NALS) return null;
                    boolean param = isParam(curType);
                    r[3 + 3 * n] = cur;
                    r[4 + 3 * n] = start;
                    r[5 + 3 * n] = param ? 1 : 0;
                    if (param) cfg += start - cur; else frame += start - cur;
                    n++;
                } else if (start != 0) {
                    return null; // bytes before the first start code
                }
                int h = b.get(i + 3) & 0xff;
                curType = nals == 5 ? (h >> 1) & 0x3f : h & 0x1f;
                cur = start;
                if (isVCL(curType)) {
                    r[0] = frame + (len - start);
                    r[1] = cfg;
                    r[2] = n;
                    r[3 + 3 * n] = start;
                    return r;
                }
                i += 2;
            }
            if (cur < 0) return null;
            // no slice: parameter sets (and others) only
            if (n >= MAX_PREFIX_NALS || len > MAX_PREFIX) return null;
            boolean param = isParam(curType);
            r[3 + 3 * n] = cur;
            r[4 + 3 * n] = len;
            r[5 + 3 * n] = param ? 1 : 0;
            if (param) cfg += len - cur; else frame += len - cur;
            n++;
            r[0] = frame;
            r[1] = cfg;
            r[2] = n;
            r[3 + 3 * n] = len;
            if (frame != 0) return null; // other units without a slice: send whole
            return r;
        }

        private boolean isParam(int t) {
            return nals == 5 ? t >= 32 && t <= 34 : t == 7 || t == 8 || t == 13 || t == 15;
        }

        private boolean isVCL(int t) { return nals == 5 ? t < 32 : t >= 1 && t <= 5; }

        private byte[] lastConfig;
        private boolean queued; // some input was accepted

        private byte[] config(ByteBuffer chan, int[] segs) {
            byte[] c = new byte[segs[1]];
            int o = 0;
            for (int i = 0; i < segs[2]; i++) {
                int a = segs[3 + 3 * i], b = segs[4 + 3 * i];
                if (segs[5 + 3 * i] == 0) continue;
                ByteBuffer src = chan.duplicate();
                src.limit(b);
                src.position(a);
                src.get(c, o, b - a);
                o += b - a;
            }
            return c;
        }

        private boolean sameConfig(ByteBuffer chan, int[] segs) {
            return lastConfig != null && java.util.Arrays.equals(lastConfig, config(chan, segs));
        }

        private void queueConfig(ByteBuffer chan, int[] segs, long us, MediaServer.Out out) throws MediaServer.Fail {
            byte[] c = config(chan, segs);
            int idx = inputBuffer(out);
            synchronized (codecOpLock) {
                if (codec == null) throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "decoder lost");
                ByteBuffer ib = codec.getInputBuffer(idx);
                if (ib == null || c.length > ib.capacity()) {
                    codec.queueInputBuffer(idx, 0, 0, 0, 0);
                    throw new MediaServer.Fail(MediaProto.ST_TOO_LARGE, "parameter sets of " + c.length + " bytes");
                }
                ib.clear();
                ib.put(c);
                codec.queueInputBuffer(idx, 0, c.length, us, MediaCodec.BUFFER_FLAG_CODEC_CONFIG);
                lastConfig = c;
            }
        }

        /** Waits for a free input buffer without holding codecOpLock across sleeps. */
        private int inputBuffer(MediaServer.Out out) throws MediaServer.Fail {
            long deadline = System.nanoTime() + INPUT_WAIT_MS * 1_000_000L;
            while (true) {
                int idx;
                synchronized (codecOpLock) {
                    if (codec == null) throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "decoder lost");
                    idx = codec.dequeueInputBuffer(0);
                }
                if (idx >= 0) return idx;
                if (out != null) collect(out, 0, false);
                if (System.nanoTime() > deadline) throw new MediaServer.Fail(MediaProto.ST_INTERNAL, "decoder stalled");
                synchronized (codecOpLock) {
                    try { codecOpLock.wait(2); } catch (InterruptedException ignored) { }
                }
            }
        }

        @Override public void more(MediaServer.Out out) throws MediaServer.Fail {
            if (codec == null) throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "decoder lost");
            if (layerID != 0) out.surface = true;
            placeHeld(out);
            if (!out.more) collect(out, 0, draining);
            finishDrain(out);
        }

        @Override public void flush(boolean discard, MediaServer.Out out) throws MediaServer.Fail {
            if (codec == null) {
                if (discard) return;
                throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "decoder lost");
            }
            if (discard) {
                flushCodec();
                return;
            }
            if (layerID != 0) out.surface = true;
            placeHeld(out);
            if (!eosSent && !out.more) {
                int idx = inputBuffer(out);
                synchronized (codecOpLock) {
                    if (codec != null) {
                        codec.queueInputBuffer(idx, 0, 0, 0, MediaCodec.BUFFER_FLAG_END_OF_STREAM);
                        eosSent = true;
                    }
                }
            }
            draining = true;
            if (!out.more) collect(out, 0, true);
            finishDrain(out);
        }

        /** After a drain delivered everything: flush so that input can follow. */
        private void finishDrain(MediaServer.Out out) {
            if (draining && !out.more) flushCodec();
        }

        private void flushCodec() {
            synchronized (codecOpLock) {
                lastConfig = null; // the browser re-sends parameter sets at the next key frame
                held = -1; // flush returns every buffer to the codec
                heldBufs.clear();
                draining = eosSent = eosSeen = false;
                pts.clear();
                if (codec == null) return;
                try {
                    codec.flush();
                } catch (RuntimeException e) {
                    recoverLocked(null);
                }
                codecOpLock.notifyAll();
            }
        }

        /** Rebuilds the codec after an error (reset, else a new instance). */
        private void recover() {
            Surface s = layerID != 0 ? registry.waitForSurface(layerID, 50) : null;
            synchronized (codecOpLock) {
                recoverLocked(s);
            }
        }

        private void recoverLocked(Surface s) {
            lastConfig = null;
            held = -1;
            heldBufs.clear();
            draining = eosSent = eosSeen = false;
            pts.clear();
            boolean surfaceMode = layerID != 0;
            Surface target = surfaceMode ? (s != null && s.isValid() ? s : registry.dummySurface()) : null;
            try {
                if (codec != null) {
                    codec.reset();
                    codec.configure(buildFormat(surfaceMode), target, null, 0);
                    configuredSurface = surfaceMode;
                    codec.start();
                    outFormat = null;
                    codecOpLock.notifyAll();
                    return;
                }
            } catch (Exception ignored) { }
            closeCodecLocked();
            try {
                startLocked(target);
            } catch (Exception e2) {
                closeCodecLocked();
            }
            codecOpLock.notifyAll();
        }

        /** Writes the held output buffer first (ByteBuffer mode); out.more when it still does not fit. */
        private void placeHeld(MediaServer.Out out) throws MediaServer.Fail {
            if (layerID != 0 || held < 0) return;
            int idx = held;
            held = -1;
            if (!place(idx, heldInfo, out)) {
                held = idx;
                out.more = true;
            }
        }

        /**
         * Dequeues output into out: waits up to firstWaitUs for the first
         * buffer; untilEos keeps waiting (up to EOS_WAIT_MS) for the end of
         * stream. Stops with out.more when the channel or the reply is full.
         */
        private void collect(MediaServer.Out out, long firstWaitUs, boolean untilEos) throws MediaServer.Fail {
            long firstDeadline = firstWaitUs > 0 ? System.nanoTime() + firstWaitUs * 1000L : 0;
            long eosDeadline = System.nanoTime() + EOS_WAIT_MS * 1_000_000L;
            boolean gotAny = false;
            for (int guard = 0; guard < 4096; guard++) {
                boolean surfaceMode = layerID != 0;
                if (out.full() || (!surfaceMode && held >= 0)) {
                    out.more = true;
                    return;
                }
                if (untilEos && eosSeen) return;
                int idx;
                synchronized (codecOpLock) {
                    if (codec == null) throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "decoder lost");
                    if (surfaceMode && heldBufs.size() >= MAX_HELD_SURFACE) {
                        return;
                    }
                    try {
                        idx = codec.dequeueOutputBuffer(info, 0);
                    } catch (MediaCodec.CodecException e) {
                        recoverLocked(null);
                        throw new MediaServer.Fail(MediaProto.ST_CORRUPT, e.getDiagnosticInfo());
                    }
                    if (idx == MediaCodec.INFO_OUTPUT_FORMAT_CHANGED) {
                        outFormat = codec.getOutputFormat();
                        continue;
                    }
                    if (idx == MediaCodec.INFO_TRY_AGAIN_LATER) {
                        long now = System.nanoTime();
                        boolean keepWaiting = (!gotAny && firstDeadline != 0 && now < firstDeadline)
                                || (untilEos && now < eosDeadline);
                        if (!keepWaiting) {
                            if (untilEos) eosSeen = true;
                            return;
                        }
                        try { codecOpLock.wait(2); } catch (InterruptedException ignored) { }
                        continue;
                    }
                    if (idx < 0) continue; // INFO_OUTPUT_BUFFERS_CHANGED
                    boolean eos = (info.flags & MediaCodec.BUFFER_FLAG_END_OF_STREAM) != 0;
                    if (info.size <= 0 && (info.flags & MediaCodec.BUFFER_FLAG_CODEC_CONFIG) == 0 && eos) {
                        codec.releaseOutputBuffer(idx, false);
                        eosSeen = true;
                        return;
                    }
                    if (info.size <= 0 || (info.flags & MediaCodec.BUFFER_FLAG_CODEC_CONFIG) != 0) {
                        codec.releaseOutputBuffer(idx, false);
                        if (eos) eosSeen = true;
                        continue;
                    }
                    if (surfaceMode) {
                        placeSurfaceLocked(idx, info, out);
                        gotAny = true;
                        if (eos) {
                            eosSeen = true;
                            return;
                        }
                        continue;
                    }
                }
                // ByteBuffer mode copy (outside codecOpLock; codecOpLock guards release)
                boolean eos = (info.flags & MediaCodec.BUFFER_FLAG_END_OF_STREAM) != 0;
                if (!place(idx, info, out)) {
                    held = idx;
                    heldInfo.set(info.offset, info.size, info.presentationTimeUs, info.flags);
                    out.more = true;
                    return;
                }
                gotAny = true;
                if (eos) {
                    eosSeen = true;
                    return;
                }
            }
        }

        /** Records a decoded Surface output buffer without copying pixels (codecOpLock held). */
        private void placeSurfaceLocked(int idx, MediaCodec.BufferInfo bi, MediaServer.Out out) {
            int fw = w, fh = h;
            MediaFormat fmt = outFormat;
            if (fmt != null) {
                if (fmt.containsKey("crop-right") && fmt.containsKey("crop-left")
                        && fmt.containsKey("crop-bottom") && fmt.containsKey("crop-top")) {
                    fw = fmt.getInteger("crop-right") - fmt.getInteger("crop-left") + 1;
                    fh = fmt.getInteger("crop-bottom") - fmt.getInteger("crop-top") + 1;
                } else {
                    if (fmt.containsKey(MediaFormat.KEY_WIDTH)) fw = fmt.getInteger(MediaFormat.KEY_WIDTH);
                    if (fmt.containsKey(MediaFormat.KEY_HEIGHT)) fh = fmt.getInteger(MediaFormat.KEY_HEIGHT);
                }
            }
            if (fw <= 0 || fw > MediaProto.MAX_DIM) fw = w;
            if (fh <= 0 || fh > MediaProto.MAX_DIM) fh = h;
            long[] t = pts.remove(bi.presentationTimeUs);
            long p = t != null ? t[0] : bi.presentationTimeUs * 1000L;
            long d = t != null ? t[1] : 0;
            long fid = ++nextFrameID;
            heldBufs.put(fid, idx);
            out.addSurface(fw, fh, fid, p, d);
        }

        /**
         * Copies output buffer idx into out as a packed I420 frame and
         * releases it; false (buffer kept) when it does not fit after the
         * frames already in out.
         */
        private boolean place(int idx, MediaCodec.BufferInfo bi, MediaServer.Out out) throws MediaServer.Fail {
            Image img = null;
            synchronized (codecOpLock) {
                if (codec == null) throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "decoder lost");
                try {
                    img = codec.getOutputImage(idx);
                } catch (RuntimeException e) {
                    img = null;
                }
            }
            try {
                if (img == null) {
                    synchronized (codecOpLock) {
                        if (codec != null) codec.releaseOutputBuffer(idx, false);
                    }
                    throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "no YUV output image from " + name);
                }
                Rect crop = img.getCropRect();
                int fw = crop.width(), fh = crop.height();
                long n = MediaProto.frameBytes(fw, fh);
                if (n < 0 || n > out.chan.capacity() || crop.left < 0 || crop.top < 0
                        || crop.right > img.getWidth() || crop.bottom > img.getHeight()) {
                    synchronized (codecOpLock) {
                        if (codec != null) codec.releaseOutputBuffer(idx, false);
                    }
                    throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "frame " + fw + "x" + fh);
                }
                if (!out.fits(n)) return false;
                Image.Plane[] pl = img.getPlanes();
                if (pl.length < 3) {
                    synchronized (codecOpLock) {
                        if (codec != null) codec.releaseOutputBuffer(idx, false);
                    }
                    throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "output image planes");
                }
                int cw = (fw + 1) / 2, ch = (fh + 1) / 2;
                int o = out.off;
                boolean ok = copyPlane(pl[0], crop.left, crop.top, fw, fh, out.chan, o);
                o += fw * fh;
                ok = ok && copyPlane(pl[1], crop.left / 2, crop.top / 2, cw, ch, out.chan, o);
                o += cw * ch;
                ok = ok && copyPlane(pl[2], crop.left / 2, crop.top / 2, cw, ch, out.chan, o);
                long[] t = pts.remove(bi.presentationTimeUs);
                long p = t != null ? t[0] : bi.presentationTimeUs * 1000L;
                long d = t != null ? t[1] : 0;
                img.close();
                img = null;
                synchronized (codecOpLock) {
                    if (codec != null) codec.releaseOutputBuffer(idx, false);
                }
                if (!ok) throw new MediaServer.Fail(MediaProto.ST_CORRUPT, "output image layout");
                out.add(fw, fh, n, p, d);
                return true;
            } finally {
                if (img != null) img.close();
            }
        }

        private byte[] row = new byte[0], packed = new byte[0];

        /** Copies a w x h window at (x, y) of plane into dst at off, tightly packed. */
        private boolean copyPlane(Image.Plane p, int x, int y, int w, int h, ByteBuffer dst, int off) {
            ByteBuffer src = p.getBuffer();
            int rs = p.getRowStride(), ps = p.getPixelStride();
            if (rs <= 0 || ps < 1 || ps > 4) return false;
            long need = (long) (y + h - 1) * rs + (long) (x + w - 1) * ps + 1;
            if (need > src.capacity()) return false;
            ByteBuffer s = src.duplicate();
            ByteBuffer d = dst.duplicate();
            int span = (w - 1) * ps + 1;
            if (row.length < span) row = new byte[span];
            if (ps > 1 && packed.length < w) packed = new byte[w];
            for (int j = 0; j < h; j++) {
                int so = (y + j) * rs + x * ps;
                d.position(off + j * w);
                if (ps == 1) {
                    s.limit(so + w);
                    s.position(so);
                    d.put(s);
                    s.limit(s.capacity());
                } else {
                    s.position(so);
                    s.get(row, 0, span);
                    for (int i = 0; i < w; i++) packed[i] = row[i * ps];
                    d.put(packed, 0, w);
                }
            }
            return true;
        }

        private void closeCodecLocked() {
            configuredSurface = false;
            if (codec == null) return;
            try { codec.stop(); } catch (RuntimeException ignored) { }
            try { codec.release(); } catch (RuntimeException ignored) { }
            codec = null;
        }

        @Override public void close() {
            int lid = layerID;
            if (lid != 0) registry.unregister(lid, this);
            synchronized (codecOpLock) {
                heldBufs.clear();
                closeCodecLocked();
                codecOpLock.notifyAll();
            }
        }
    }
}
