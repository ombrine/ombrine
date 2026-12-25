package org.ombrine.browser;

import android.Manifest;
import android.content.Context;
import android.content.pm.PackageManager;
import android.graphics.ImageFormat;
import android.hardware.camera2.CameraAccessException;
import android.hardware.camera2.CameraCaptureSession;
import android.hardware.camera2.CameraCharacteristics;
import android.hardware.camera2.CameraDevice;
import android.hardware.camera2.CameraManager;
import android.hardware.camera2.CaptureRequest;
import android.hardware.camera2.params.StreamConfigurationMap;
import android.media.AudioDeviceInfo;
import android.media.AudioFormat;
import android.media.AudioManager;
import android.media.AudioRecord;
import android.media.Image;
import android.media.ImageReader;
import android.media.MediaRecorder;
import android.media.audiofx.AcousticEchoCanceler;
import android.media.audiofx.AutomaticGainControl;
import android.media.audiofx.NoiseSuppressor;
import android.os.Build;
import android.os.Handler;
import android.os.HandlerThread;
import android.os.SystemClock;
import android.system.Os;
import android.system.OsConstants;
import android.util.Log;
import android.util.Range;
import android.util.Size;
import android.view.Display;
import android.view.Surface;

import java.io.EOFException;
import java.io.FileDescriptor;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.util.ArrayList;
import java.util.Collections;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.ThreadFactory;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicInteger;

/**
 * Android microphone (AudioRecord) and camera (Camera2) capture for
 * getUserMedia (android/PROTOCOL.md, "Media capture"). No CameraX or
 * third-party libraries. Runtime permissions are requested only when Go
 * sends REQ_CAPTURE_PERM (after Ombrine's own prompt is accepted).
 * All active sessions stop and release their hardware immediately when
 * Go closes the stream socket, when the app stops (background), or when
 * the browser disconnects.
 */
final class Capture {
    private static final String TAG = "ombrine-capture";
    private static final int MAX_AUDIO_STREAMS = 4;
    private static final int MAX_VIDEO_STREAMS = 2;
    private static final int MAX_DEVICES = 10; // 10 * 6 items = 60 <= 64

    private final Shell shell;
    private final Context app;
    private final ExecutorService devsExec = newSingleDaemonExecutor("ombrine-cap-devs");
    private final ExecutorService audioExec = newSingleDaemonExecutor("ombrine-mic-open");
    private final ExecutorService videoExec = newSingleDaemonExecutor("ombrine-cam-open");
    private final List<AudioSession> audioSessions = new ArrayList<>();
    private final List<VideoSession> videoSessions = new ArrayList<>();
    private final Map<String, VideoSession> lastVideoByCam = new HashMap<>();
    private VideoSession pendingVideo;
    private boolean stopped; // true while Activity is stopped (background)
    private int closeGen;    // bumped on every closeAll() to catch concurrent opens

    Capture(Shell shell, Context app) {
        this.shell = shell;
        this.app = app;
    }

    private static ExecutorService newSingleDaemonExecutor(final String name) {
        return Executors.newSingleThreadExecutor(new ThreadFactory() {
            @Override public Thread newThread(Runnable r) {
                Thread t = new Thread(r, name);
                t.setDaemon(true);
                return t;
            }
        });
    }

    // ---- device enumeration (no runtime permission needed) ------------------

    void listDevices(final int req) {
        devsExec.execute(new Runnable() { public void run() {
            List<String> items = new ArrayList<>();
            int count = 0;

            // 1. Microphones
            boolean hasMic = app.getPackageManager().hasSystemFeature(PackageManager.FEATURE_MICROPHONE);
            AudioManager am = (AudioManager) app.getSystemService(Context.AUDIO_SERVICE);
            AudioDeviceInfo[] inputs = am != null ? am.getDevices(AudioManager.GET_DEVICES_INPUTS) : null;
            if (hasMic || (inputs != null && inputs.length > 0)) {
                items.add("audioinput");
                items.add("android:mic:default");
                items.add("Default microphone");
                items.add("");
                items.add("1");
                items.add("48000:1");
                count++;
            }

            // 2. Cameras (Camera2)
            CameraManager cm = (CameraManager) app.getSystemService(Context.CAMERA_SERVICE);
            if (cm != null) {
                try {
                    String[] ids = cm.getCameraIdList();
                    // Prefer front-facing camera as default for video calls.
                    String defaultCam = null;
                    for (String id : ids) {
                        try {
                            Integer lens = cm.getCameraCharacteristics(id).get(CameraCharacteristics.LENS_FACING);
                            if (lens != null && lens == CameraCharacteristics.LENS_FACING_FRONT) {
                                defaultCam = id;
                                break;
                            }
                        } catch (Exception ignored) { }
                    }
                    if (defaultCam == null && ids.length > 0) defaultCam = ids[0];

                    for (String id : ids) {
                        if (count >= MAX_DEVICES) break;
                        try {
                            CameraCharacteristics cc = cm.getCameraCharacteristics(id);
                            StreamConfigurationMap map = cc.get(CameraCharacteristics.SCALER_STREAM_CONFIGURATION_MAP);
                            if (map == null) continue;
                            Size[] sizes = map.getOutputSizes(ImageFormat.YUV_420_888);
                            if (sizes == null || sizes.length == 0) continue;
                            Integer lens = cc.get(CameraCharacteristics.LENS_FACING);
                            String facing = "";
                            String label = "Camera " + id;
                            if (lens != null) {
                                if (lens == CameraCharacteristics.LENS_FACING_FRONT) {
                                    facing = "user";
                                    label = "Front camera";
                                } else if (lens == CameraCharacteristics.LENS_FACING_BACK) {
                                    facing = "environment";
                                    label = "Back camera";
                                } else if (lens == CameraCharacteristics.LENS_FACING_EXTERNAL) {
                                    label = "External camera";
                                }
                            }
                            StringBuilder fmts = new StringBuilder();
                            int added = 0;
                            for (Size sz : sizes) {
                                if (sz.getWidth() > CaptureProto.MAX_CAMERA_DIM || sz.getHeight() > CaptureProto.MAX_CAMERA_DIM) continue;
                                if (added >= 12) break;
                                if (added > 0) fmts.append(',');
                                fmts.append(sz.getWidth()).append('x').append(sz.getHeight()).append("@30");
                                added++;
                            }
                            if (added == 0) continue;
                            items.add("videoinput");
                            items.add("android:cam:" + id);
                            items.add(label);
                            items.add(facing);
                            items.add(id.equals(defaultCam) ? "1" : "0");
                            items.add(fmts.toString());
                            count++;
                        } catch (Exception e) {
                            Log.w(TAG, "camera " + id + " info", e);
                        }
                    }
                } catch (Exception e) {
                    Log.w(TAG, "camera list", e);
                }
            }
            shell.reply(req, Wire.OK, items.toArray(new String[0]));
        }});
    }

    // ---- runtime permissions ------------------------------------------------

    void requestPermission(final int req, final String[] items) {
        if (items.length != 1) {
            shell.replyError(req, Wire.ERROR, "bad permission request");
            return;
        }
        final String perm;
        if ("camera".equals(items[0])) {
            perm = Manifest.permission.CAMERA;
        } else if ("microphone".equals(items[0])) {
            perm = Manifest.permission.RECORD_AUDIO;
        } else {
            shell.replyError(req, Wire.ERROR, "unknown capture permission");
            return;
        }
        if (app.checkSelfPermission(perm) == PackageManager.PERMISSION_GRANTED) {
            shell.reply(req, Wire.OK, new String[0]);
            return;
        }
        shell.main.post(new Runnable() { public void run() {
            MainActivity a = shell.act;
            if (a == null || a.isDestroyed() || a.isFinishing()) {
                shell.replyError(req, Wire.CANCELLED, "no window");
                return;
            }
            a.requestCapturePermission(req, perm);
        }});
    }

    // ---- lifecycle / shutdown -----------------------------------------------

    void lifecycle(int state) {
        if (state == 2) { // onStop: release camera and mic immediately in background
            synchronized (this) { stopped = true; }
            closeAll();
        } else if (state == 3 || state == 0) { // onStart / onResume
            synchronized (this) { stopped = false; }
        }
    }

    void closeAll() {
        List<AudioSession> as;
        List<VideoSession> vs;
        VideoSession pending;
        synchronized (this) {
            closeGen++;
            as = new ArrayList<>(audioSessions);
            audioSessions.clear();
            vs = new ArrayList<>(videoSessions);
            videoSessions.clear();
            pending = pendingVideo;
        }
        for (AudioSession s : as) s.close();
        for (VideoSession s : vs) s.close();
        if (pending != null) pending.close();
    }

    // ---- audio capture (AudioRecord) ----------------------------------------

    void openAudio(final int req, final int flags, final String[] items, final FileDescriptor fd) {
        if (app.checkSelfPermission(Manifest.permission.RECORD_AUDIO) != PackageManager.PERMISSION_GRANTED) {
            Wire.closeQuietly(fd);
            shell.replyError(req, Wire.CANCELLED, "microphone permission not granted");
            return;
        }
        final int rate, ch, frames;
        try {
            if (items.length != 4) throw new IllegalArgumentException("bad audio capture request");
            rate = Integer.parseInt(items[1]);
            ch = Integer.parseInt(items[2]);
            frames = Integer.parseInt(items[3]);
            if (rate < 8000 || rate > 192000 || ch < 1 || ch > 2 || frames < 1 || frames > rate) {
                throw new IllegalArgumentException("bad audio capture format");
            }
        } catch (Exception e) {
            Wire.closeQuietly(fd);
            shell.replyError(req, Wire.ERROR, e.getMessage());
            return;
        }
        final boolean voice = (flags & CaptureProto.FLAG_VOICE) != 0;
        audioExec.execute(new Runnable() { public void run() {
            openAudioAsync(req, rate, ch, frames, voice, fd);
        }});
    }

    private void openAudioAsync(int req, int rate, int ch, int frames, boolean voice, FileDescriptor fd) {
        final int myGen;
        int rejectStatus = 0;
        String rejectMsg = null;
        synchronized (this) {
            if (stopped) {
                rejectStatus = Wire.CANCELLED;
                rejectMsg = "app in background";
                myGen = 0;
            } else if (audioSessions.size() >= MAX_AUDIO_STREAMS) {
                rejectStatus = Wire.ERROR;
                rejectMsg = "too many audio capture streams";
                myGen = 0;
            } else {
                myGen = closeGen;
            }
        }
        if (rejectMsg != null) {
            Wire.closeQuietly(fd);
            shell.replyError(req, rejectStatus, rejectMsg);
            return;
        }
        final AudioSession s;
        try {
            s = new AudioSession(fd, rate, ch, frames, voice);
        } catch (Exception e) {
            Log.w(TAG, "openAudio", e);
            Wire.closeQuietly(fd);
            shell.replyError(req, Wire.ERROR, e.getMessage() != null ? e.getMessage() : e.toString());
            return;
        }
        boolean cancelled = false;
        synchronized (this) {
            if (stopped || closeGen != myGen) {
                cancelled = true;
            } else {
                audioSessions.add(s);
            }
        }
        if (cancelled) {
            s.close();
            s.releaseResources();
            shell.replyError(req, Wire.CANCELLED, "app in background");
            return;
        }
        shell.reply(req, Wire.OK, new String[]{Integer.toString(s.rate), Integer.toString(s.procFlags)});
        s.fdRefs.incrementAndGet(); // reference held by watchPeerClose()
        Thread eof = new Thread(new Runnable() { public void run() { s.watchPeerClose(); } }, "ombrine-mic-eof");
        eof.setDaemon(true);
        try {
            eof.start();
        } catch (Throwable t) {
            s.releaseFd();
            s.close();
            synchronized (this) { audioSessions.remove(s); }
            s.releaseResources();
            return;
        }
        Thread t = new Thread(s, "ombrine-mic");
        t.setDaemon(true);
        t.setPriority(Thread.MAX_PRIORITY);
        try {
            t.start();
        } catch (Throwable err) {
            s.close();
            synchronized (this) { audioSessions.remove(s); }
            s.releaseResources();
        }
    }

    private final class AudioSession implements Runnable {
        final FileDescriptor fd;
        final FileOutputStream out;
        final AudioRecord rec;
        final int rate, ch, frames, procFlags;
        final AcousticEchoCanceler aec;
        final NoiseSuppressor ns;
        final AutomaticGainControl agc;
        final AtomicBoolean closed = new AtomicBoolean(false);
        final AtomicBoolean released = new AtomicBoolean(false);
        final AtomicInteger fdRefs = new AtomicInteger(1); // owner/run + optional eof watcher

        AudioSession(FileDescriptor fd, int rate, int ch, int frames, boolean voice) {
            this.fd = fd;
            this.rate = rate;
            this.ch = ch;
            this.frames = Math.min(frames, (CaptureProto.MAX_AUDIO_PAYLOAD - 8) / (4 * ch));
            int mask = ch == 1 ? AudioFormat.CHANNEL_IN_MONO : AudioFormat.CHANNEL_IN_STEREO;
            int minBuf = AudioRecord.getMinBufferSize(rate, mask, AudioFormat.ENCODING_PCM_FLOAT);
            if (minBuf <= 0) throw new IllegalStateException("unsupported audio capture format");
            int bufBytes = Math.max(minBuf, this.frames * ch * 4 * 4);
            int source = voice ? MediaRecorder.AudioSource.VOICE_COMMUNICATION : MediaRecorder.AudioSource.MIC;
            AudioRecord r = new AudioRecord.Builder()
                    .setAudioSource(source)
                    .setAudioFormat(new AudioFormat.Builder()
                            .setEncoding(AudioFormat.ENCODING_PCM_FLOAT)
                            .setSampleRate(rate)
                            .setChannelMask(mask)
                            .build())
                    .setBufferSizeInBytes(bufBytes)
                    .build();
            int pf = 0;
            AcousticEchoCanceler a = null;
            NoiseSuppressor n = null;
            AutomaticGainControl g = null;
            FileOutputStream outStream;
            try {
                if (r.getState() != AudioRecord.STATE_INITIALIZED) {
                    throw new IllegalStateException("AudioRecord failed to initialize");
                }
                if (voice) {
                    int sid = r.getAudioSessionId();
                    try {
                        if (AcousticEchoCanceler.isAvailable()) {
                            a = AcousticEchoCanceler.create(sid);
                            if (a != null) { a.setEnabled(true); if (a.getEnabled()) pf |= CaptureProto.PROC_AEC; }
                        }
                    } catch (Exception ignored) { }
                    try {
                        if (NoiseSuppressor.isAvailable()) {
                            n = NoiseSuppressor.create(sid);
                            if (n != null) { n.setEnabled(true); if (n.getEnabled()) pf |= CaptureProto.PROC_NS; }
                        }
                    } catch (Exception ignored) { }
                    try {
                        if (AutomaticGainControl.isAvailable()) {
                            g = AutomaticGainControl.create(sid);
                            if (g != null) { g.setEnabled(true); if (g.getEnabled()) pf |= CaptureProto.PROC_AGC; }
                        }
                    } catch (Exception ignored) { }
                }
                outStream = new FileOutputStream(fd);
                r.startRecording();
            } catch (RuntimeException e) {
                try { if (a != null) a.release(); } catch (Exception ignored) { }
                try { if (n != null) n.release(); } catch (Exception ignored) { }
                try { if (g != null) g.release(); } catch (Exception ignored) { }
                try { r.release(); } catch (Exception ignored) { }
                throw e;
            }
            this.rec = r;
            this.aec = a;
            this.ns = n;
            this.agc = g;
            this.procFlags = pf;
            this.out = outStream;
        }

        void close() {
            if (!closed.compareAndSet(false, true)) return;
            try { rec.stop(); } catch (Exception ignored) { }
            try { Os.shutdown(fd, OsConstants.SHUT_RDWR); } catch (Exception ignored) { }
        }

        void releaseFd() {
            if (fdRefs.decrementAndGet() == 0) {
                Wire.closeQuietly(fd);
            }
        }

        void releaseResources() {
            if (!released.compareAndSet(false, true)) return;
            try { rec.stop(); } catch (Exception ignored) { }
            try { if (aec != null) aec.release(); } catch (Exception ignored) { }
            try { if (ns != null) ns.release(); } catch (Exception ignored) { }
            try { if (agc != null) agc.release(); } catch (Exception ignored) { }
            try { rec.release(); } catch (Exception ignored) { }
            releaseFd();
        }

        /** Watches for Go closing the stream socket so AudioRecord stops immediately. */
        void watchPeerClose() {
            try {
                InputStream in = new FileInputStream(fd);
                byte[] b = new byte[16];
                while (!closed.get()) {
                    if (in.read(b) < 0) break;
                }
            } catch (IOException ignored) {
            } finally {
                close();
                releaseFd();
            }
        }

        @Override
        public void run() {
            float[] samples = new float[frames * ch];
            byte[] pkt = new byte[CaptureProto.HEADER + 8 + samples.length * 4];
            try {
                while (!closed.get()) {
                    int n = rec.read(samples, 0, samples.length, AudioRecord.READ_BLOCKING);
                    if (n < 0) {
                        Log.w(TAG, "AudioRecord.read: " + n);
                        break;
                    }
                    if (n == 0) continue;
                    // Round down to whole frames.
                    n -= n % ch;
                    if (n <= 0) continue;
                    int len = CaptureProto.encodeAudioPacket(SystemClock.elapsedRealtimeNanos(), samples, n, pkt);
                    out.write(pkt, 0, len);
                }
            } catch (IOException e) {
                // Go closed the socket (page stopped track, navigated or went to background).
            } catch (Exception e) {
                Log.w(TAG, "mic stream", e);
            } finally {
                close();
                synchronized (Capture.this) { audioSessions.remove(this); }
                releaseResources();
            }
        }
    }

    // ---- video capture (Camera2) --------------------------------------------

    void openVideo(final int req, final int flags, final String[] items, final FileDescriptor fd) {
        if (app.checkSelfPermission(Manifest.permission.CAMERA) != PackageManager.PERMISSION_GRANTED) {
            Wire.closeQuietly(fd);
            shell.replyError(req, Wire.CANCELLED, "camera permission not granted");
            return;
        }
        final String devId;
        final int wantW, wantH, wantFPS;
        try {
            if (items.length != 4) throw new IllegalArgumentException("bad video capture request");
            devId = items[0];
            wantW = Integer.parseInt(items[1]);
            wantH = Integer.parseInt(items[2]);
            wantFPS = Integer.parseInt(items[3]);
            if (wantW < 1 || wantW > CaptureProto.MAX_VIDEO_DIM || wantH < 1 || wantH > CaptureProto.MAX_VIDEO_DIM
                    || wantFPS < 1 || wantFPS > 60) {
                throw new IllegalArgumentException("bad video capture format");
            }
        } catch (Exception e) {
            Wire.closeQuietly(fd);
            shell.replyError(req, Wire.ERROR, e.getMessage());
            return;
        }
        videoExec.execute(new Runnable() { public void run() {
            openVideoAsync(req, devId, wantW, wantH, wantFPS, fd);
        }});
    }

    private void openVideoAsync(int req, String devId, int wantW, int wantH, int wantFPS, FileDescriptor fd) {
        CameraManager cm = (CameraManager) app.getSystemService(Context.CAMERA_SERVICE);
        if (cm == null) {
            Wire.closeQuietly(fd);
            shell.replyError(req, Wire.NOT_FOUND, "no camera manager");
            return;
        }
        VideoSession vs = null;
        try {
            String camId = resolveCameraId(cm, devId);
            if (camId == null) {
                Wire.closeQuietly(fd);
                shell.replyError(req, Wire.NOT_FOUND, "camera not found");
                return;
            }
            CameraCharacteristics cc = cm.getCameraCharacteristics(camId);
            StreamConfigurationMap map = cc.get(CameraCharacteristics.SCALER_STREAM_CONFIGURATION_MAP);
            Size[] sizes = map != null ? map.getOutputSizes(ImageFormat.YUV_420_888) : null;
            if (sizes == null || sizes.length == 0) {
                Wire.closeQuietly(fd);
                shell.replyError(req, Wire.NOT_FOUND, "no YUV sizes");
                return;
            }
            int[][] pairs = new int[sizes.length][2];
            for (int i = 0; i < sizes.length; i++) {
                pairs[i][0] = sizes[i].getWidth();
                pairs[i][1] = sizes[i].getHeight();
            }
            int[] best = CaptureProto.pickBestSize(pairs, wantW, wantH);
            if (best == null) {
                Wire.closeQuietly(fd);
                shell.replyError(req, Wire.NOT_FOUND, "no suitable camera size");
                return;
            }
            Range<Integer>[] availFps = cc.get(CameraCharacteristics.CONTROL_AE_AVAILABLE_TARGET_FPS_RANGES);
            Range<Integer> fpsRange = null;
            int actualFPS = wantFPS;
            if (availFps != null && availFps.length > 0) {
                int[][] fpairs = new int[availFps.length][2];
                for (int i = 0; i < availFps.length; i++) {
                    fpairs[i][0] = availFps[i].getLower();
                    fpairs[i][1] = availFps[i].getUpper();
                }
                int[] bestFps = CaptureProto.pickBestFpsRange(fpairs, wantFPS);
                if (bestFps != null) {
                    fpsRange = new Range<>(bestFps[0], bestFps[1]);
                    actualFPS = bestFps[1];
                }
            }
            int sensorOrient = cc.get(CameraCharacteristics.SENSOR_ORIENTATION) != null
                    ? cc.get(CameraCharacteristics.SENSOR_ORIENTATION) : 0;
            Integer lens = cc.get(CameraCharacteristics.LENS_FACING);
            boolean front = lens != null && lens == CameraCharacteristics.LENS_FACING_FRONT;

            // Close any existing or still-closing session on the same camera
            // and wait for CameraDevice.close() before reopening it.
            final int myGen;
            List<VideoSession> toClose = new ArrayList<>();
            VideoSession prevCam = null;
            int rejectStatus = 0;
            String rejectMsg = null;
            synchronized (this) {
                if (stopped) {
                    rejectStatus = Wire.CANCELLED;
                    rejectMsg = "app in background";
                    myGen = 0;
                } else {
                    for (VideoSession cur : videoSessions) {
                        if (camId.equals(cur.camId)) toClose.add(cur);
                    }
                    if (videoSessions.size() - toClose.size() >= MAX_VIDEO_STREAMS) {
                        rejectStatus = Wire.ERROR;
                        rejectMsg = "too many camera streams";
                        myGen = 0;
                    } else {
                        videoSessions.removeAll(toClose);
                        prevCam = lastVideoByCam.get(camId);
                        myGen = closeGen;
                    }
                }
            }
            if (rejectMsg != null) {
                Wire.closeQuietly(fd);
                shell.replyError(req, rejectStatus, rejectMsg);
                return;
            }
            for (VideoSession cur : toClose) {
                cur.close();
                cur.awaitClosed(3000);
            }
            if (prevCam != null && !toClose.contains(prevCam)) {
                prevCam.close();
                prevCam.awaitClosed(3000);
            }

            vs = new VideoSession(cm, camId, best[0], best[1], actualFPS, fpsRange, sensorOrient, front, fd);
            boolean cancelled = false;
            synchronized (this) {
                if (stopped || closeGen != myGen) {
                    cancelled = true;
                } else {
                    pendingVideo = vs;
                    lastVideoByCam.put(camId, vs);
                }
            }
            if (cancelled) {
                vs.close();
                shell.replyError(req, Wire.CANCELLED, "app in background");
                return;
            }
            boolean started;
            try {
                started = vs.start();
            } finally {
                synchronized (this) {
                    if (pendingVideo == vs) pendingVideo = null;
                }
            }
            if (!started) {
                vs.close();
                shell.replyError(req, Wire.ERROR, "camera failed to start");
                return;
            }
            synchronized (this) {
                if (stopped || closeGen != myGen) {
                    cancelled = true;
                } else {
                    videoSessions.add(vs);
                }
            }
            if (cancelled) {
                vs.close();
                shell.replyError(req, Wire.CANCELLED, "app in background");
                return;
            }
            shell.reply(req, Wire.OK, new String[]{
                    Integer.toString(vs.width),
                    Integer.toString(vs.height),
                    Integer.toString(vs.fps)
            });
        } catch (SecurityException e) {
            if (vs != null) vs.close();
            else Wire.closeQuietly(fd);
            shell.replyError(req, Wire.CANCELLED, "camera permission denied");
        } catch (Exception e) {
            Log.w(TAG, "openVideo", e);
            if (vs != null) vs.close();
            else Wire.closeQuietly(fd);
            shell.replyError(req, Wire.ERROR, e.getMessage() != null ? e.getMessage() : e.toString());
        }
    }

    private static String resolveCameraId(CameraManager cm, String devId) throws CameraAccessException {
        String[] ids = cm.getCameraIdList();
        if (ids.length == 0) return null;
        boolean[] isFront = new boolean[ids.length];
        if (devId == null || devId.isEmpty()) {
            for (int i = 0; i < ids.length; i++) {
                Integer lens = cm.getCameraCharacteristics(ids[i]).get(CameraCharacteristics.LENS_FACING);
                isFront[i] = lens != null && lens == CameraCharacteristics.LENS_FACING_FRONT;
            }
        }
        return CaptureProto.resolveCameraId(ids, isFront, devId);
    }

    @SuppressWarnings("deprecation")
    private int displayDegrees() {
        MainActivity a = shell.act;
        if (a == null) return 0;
        try {
            Display d = Build.VERSION.SDK_INT >= 30 ? a.getDisplay() : a.getWindowManager().getDefaultDisplay();
            int r = d != null ? d.getRotation() : Surface.ROTATION_0;
            switch (r) {
                case Surface.ROTATION_90: return 90;
                case Surface.ROTATION_180: return 180;
                case Surface.ROTATION_270: return 270;
                default: return 0;
            }
        } catch (Exception e) {
            return 0;
        }
    }

    private final class VideoSession {
        final CameraManager cm;
        final String camId;
        final int width, height, fps, sensorOrient;
        final Range<Integer> fpsRange;
        final boolean front;
        final FileDescriptor fd;
        final FileOutputStream out;
        final byte[] frameBuf;

        final HandlerThread thread;
        final Handler handler;
        final AtomicBoolean closed = new AtomicBoolean(false);
        final AtomicInteger inFlight = new AtomicInteger(0);
        final AtomicInteger fdRefs = new AtomicInteger(1); // teardown on handler + optional ack reader
        final CountDownLatch ready = new CountDownLatch(1);
        final CountDownLatch closedLatch = new CountDownLatch(1);
        volatile boolean startedOK;
        volatile Throwable startErr;

        // Owned by handler thread:
        ImageReader reader;
        CameraDevice device;
        CameraCaptureSession session;
        boolean openPending;
        boolean teardownRan;
        boolean finished;

        VideoSession(CameraManager cm, String camId, int w, int h, int fps, Range<Integer> fpsRange, int sensorOrient, boolean front, FileDescriptor fd) {
            this.cm = cm;
            this.camId = camId;
            this.width = w;
            this.height = h;
            this.fps = fps;
            this.fpsRange = fpsRange;
            this.sensorOrient = sensorOrient;
            this.front = front;
            this.fd = fd;
            this.out = new FileOutputStream(fd);
            this.frameBuf = new byte[CaptureProto.HEADER + CaptureProto.VIDEO_HEADER + CaptureProto.i420Size(w, h)];
            this.thread = new HandlerThread("ombrine-cam-" + camId);
            this.thread.setDaemon(true);
            this.thread.start();
            this.handler = new Handler(this.thread.getLooper());
        }

        boolean start() throws CameraAccessException, InterruptedException {
            if (closed.get()) return false;

            // Start ACK / EOF reader thread so closing the socket on Go side
            // stops and releases the camera immediately.
            fdRefs.incrementAndGet(); // reference held by readAcks()
            Thread ackThread = new Thread(new Runnable() { public void run() { readAcks(); } }, "ombrine-cam-ack");
            ackThread.setDaemon(true);
            try {
                ackThread.start();
            } catch (Throwable t) {
                releaseFd();
                throw t;
            }

            boolean posted = handler.post(new Runnable() { public void run() {
                if (closed.get()) {
                    ready.countDown();
                    return;
                }
                try {
                    reader = ImageReader.newInstance(width, height, ImageFormat.YUV_420_888, 3);
                    reader.setOnImageAvailableListener(new ImageReader.OnImageAvailableListener() {
                        @Override public void onImageAvailable(ImageReader r) { onImage(r); }
                    }, handler);
                    openPending = true;
                    cm.openCamera(camId, new CameraDevice.StateCallback() {
                        @Override public void onOpened(CameraDevice cam) {
                            openPending = false;
                            if (closed.get()) {
                                try { cam.close(); } catch (Exception ignored) { }
                                ready.countDown();
                                if (teardownRan) finishTeardown();
                                return;
                            }
                            device = cam;
                            startSession(cam);
                        }
                        @Override public void onDisconnected(CameraDevice cam) {
                            openPending = false;
                            try { cam.close(); } catch (Exception ignored) { }
                            ready.countDown();
                            close();
                            if (teardownRan) finishTeardown();
                        }
                        @Override public void onError(CameraDevice cam, int error) {
                            Log.w(TAG, "camera " + camId + " error " + error);
                            openPending = false;
                            try { cam.close(); } catch (Exception ignored) { }
                            ready.countDown();
                            close();
                            if (teardownRan) finishTeardown();
                        }
                    }, handler);
                } catch (Throwable t) {
                    openPending = false;
                    startErr = t;
                    ready.countDown();
                    close();
                }
            }});
            if (!posted) {
                ready.countDown();
                return false;
            }

            ready.await(8, TimeUnit.SECONDS);
            Throwable err = startErr;
            if (err != null) {
                if (err instanceof CameraAccessException) throw (CameraAccessException) err;
                if (err instanceof RuntimeException) throw (RuntimeException) err;
                throw new RuntimeException(err);
            }
            return startedOK && !closed.get();
        }

        @SuppressWarnings("deprecation")
        private void startSession(final CameraDevice cam) {
            try {
                Surface surf = reader.getSurface();
                cam.createCaptureSession(Collections.singletonList(surf), new CameraCaptureSession.StateCallback() {
                    @Override public void onConfigured(CameraCaptureSession s) {
                        if (closed.get()) {
                            s.close();
                            ready.countDown();
                            return;
                        }
                        session = s;
                        try {
                            CaptureRequest.Builder req = cam.createCaptureRequest(CameraDevice.TEMPLATE_PREVIEW);
                            req.addTarget(surf);
                            req.set(CaptureRequest.CONTROL_AF_MODE, CaptureRequest.CONTROL_AF_MODE_CONTINUOUS_VIDEO);
                            if (fpsRange != null) {
                                req.set(CaptureRequest.CONTROL_AE_TARGET_FPS_RANGE, fpsRange);
                            }
                            s.setRepeatingRequest(req.build(), null, handler);
                            startedOK = true;
                        } catch (Exception e) {
                            Log.w(TAG, "repeating request", e);
                        }
                        ready.countDown();
                    }
                    @Override public void onConfigureFailed(CameraCaptureSession s) {
                        Log.w(TAG, "camera configure failed");
                        ready.countDown();
                        close();
                    }
                }, handler);
            } catch (Exception e) {
                Log.w(TAG, "createCaptureSession", e);
                ready.countDown();
                close();
            }
        }

        private void onImage(ImageReader r) {
            Image img = null;
            try {
                img = r.acquireLatestImage();
                if (img == null || closed.get()) return;
                if (inFlight.get() >= 2) return; // drop frame under backpressure
                Image.Plane[] planes = img.getPlanes();
                if (planes == null || planes.length < 3) return;
                int w = img.getWidth(), h = img.getHeight();
                if (w != width || h != height) return;
                int rot = CaptureProto.computeRotation(sensorOrient, front, displayDegrees());
                int total = CaptureProto.writeVideoHeader(w, h, rot, img.getTimestamp(), frameBuf);
                CaptureProto.packYUV420ToI420(
                        w, h,
                        planes[0].getBuffer(), planes[0].getRowStride(), planes[0].getPixelStride(),
                        planes[1].getBuffer(), planes[1].getRowStride(), planes[1].getPixelStride(),
                        planes[2].getBuffer(), planes[2].getRowStride(), planes[2].getPixelStride(),
                        frameBuf, CaptureProto.HEADER + CaptureProto.VIDEO_HEADER);
                inFlight.incrementAndGet();
                out.write(frameBuf, 0, total);
            } catch (IOException e) {
                close();
            } catch (Exception e) {
                Log.w(TAG, "onImage", e);
            } finally {
                if (img != null) img.close();
            }
        }

        private void releaseFd() {
            if (fdRefs.decrementAndGet() == 0) {
                Wire.closeQuietly(fd);
            }
        }

        private void readAcks() {
            try {
                InputStream in = new FileInputStream(fd);
                byte[] hdr = new byte[CaptureProto.HEADER];
                while (!closed.get()) {
                    int off = 0;
                    while (off < hdr.length) {
                        int n = in.read(hdr, off, hdr.length - off);
                        if (n < 0) throw new EOFException();
                        off += n;
                    }
                    if (!CaptureProto.isValidVideoAck(hdr)) {
                        throw new IOException("bad video ack frame");
                    }
                    int cur = inFlight.decrementAndGet();
                    if (cur < 0) inFlight.set(0);
                }
            } catch (IOException ignored) {
                // EOF, shutdown, or malformed ack: Go closed the camera stream.
            } finally {
                close();
                releaseFd();
            }
        }

        void awaitClosed(long timeoutMs) {
            try {
                closedLatch.await(timeoutMs, TimeUnit.MILLISECONDS);
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
            }
        }

        /** Runs on handler thread (or fallback when handler is gone). */
        private void finishTeardown() {
            if (finished) return;
            finished = true;
            closedLatch.countDown();
            synchronized (Capture.this) {
                if (lastVideoByCam.get(camId) == VideoSession.this) {
                    lastVideoByCam.remove(camId);
                }
            }
            thread.quitSafely();
        }

        void close() {
            if (!closed.compareAndSet(false, true)) return;
            synchronized (Capture.this) { videoSessions.remove(this); }
            ready.countDown();
            try { Os.shutdown(fd, OsConstants.SHUT_RDWR); } catch (Exception ignored) { }
            boolean posted = handler.post(new Runnable() { public void run() {
                teardownRan = true;
                try {
                    CameraCaptureSession s = session; session = null;
                    if (s != null) try { s.close(); } catch (Exception ignored) { }
                    CameraDevice d = device; device = null;
                    if (d != null) try { d.close(); } catch (Exception ignored) { }
                    ImageReader r = reader; reader = null;
                    if (r != null) try { r.close(); } catch (Exception ignored) { }
                } finally {
                    releaseFd();
                    if (!openPending) {
                        finishTeardown();
                    } else {
                        // Wait briefly for in-flight openCamera() callback so
                        // a late CameraDevice is closed rather than dropped.
                        handler.postDelayed(new Runnable() { public void run() {
                            finishTeardown();
                        }}, 3000);
                    }
                }
            }});
            if (!posted) {
                releaseFd();
                closedLatch.countDown();
                synchronized (Capture.this) {
                    if (lastVideoByCam.get(camId) == VideoSession.this) {
                        lastVideoByCam.remove(camId);
                    }
                }
            }
        }
    }
}
