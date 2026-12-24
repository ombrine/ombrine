package org.ombrine.browser;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.media.AudioAttributes;
import android.media.AudioFocusRequest;
import android.media.AudioFormat;
import android.media.AudioManager;
import android.media.AudioTimestamp;
import android.media.AudioTrack;
import android.os.Handler;
import android.os.HandlerThread;
import android.os.SystemClock;
import android.system.Os;
import android.system.OsConstants;
import android.util.Log;

import java.io.EOFException;
import java.io.FileDescriptor;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.util.ArrayList;
import java.util.List;

/**
 * Audio output for the browser (android/PROTOCOL.md, "Audio output"). Each
 * stream the browser opens (REQUEST 11) is an AudioTrack fed from its own
 * stream socket by a reader thread; position reports go back on the same
 * socket from the "ombrine-audio" handler thread, which also applies the
 * policy:
 *
 * - audio focus is held while some stream plays sound; a transient loss
 *   (a call) pauses every stream until focus returns, a "can duck" loss is
 *   left to the system's automatic ducking, a permanent loss pauses the
 *   audible streams until the page plays them again (RESUME);
 * - headphones or Bluetooth disconnecting (ACTION_AUDIO_BECOMING_NOISY)
 *   pauses the audible streams the same way; any other route change is
 *   followed by AudioTrack itself, and the reported latency follows the
 *   new route's timestamps;
 * - in the background, streams that are silent are paused (a Web Audio
 *   context with nothing to say) while streams playing sound and call
 *   outputs keep going, under a mediaPlayback foreground service
 *   (PlaybackService) so that the system does not freeze the app.
 */
final class Audio {
    private static final String TAG = "ombrine-audio";

    // REQUEST 11 flags
    static final int LOW_LATENCY = 1, CALL = 2;
    // stream socket messages (little-endian u32 type, u32 length, payload)
    private static final int DATA = 1, PAUSE = 2, RESUME = 3, FLUSH = 4, AUDIBLE = 5, POS = 101;
    private static final int MAX_PAYLOAD = 1 << 16;
    static final int MAX_STREAMS = 16;
    private static final long FOCUS_HOLD_MS = 5000, SERVICE_HOLD_MS = 10000;

    private final Shell shell;
    private final Context app;
    private final AudioManager am;
    private final Handler h;
    private final List<Out> outs = new ArrayList<>();

    // policy state, guarded by this
    private boolean foreground = true;
    private boolean focusHeld, focusPaused;
    private AudioFocusRequest focusReq;
    private long activeAt; // uptime of the last update that found sound playing
    private boolean noisyOn, serviceOn, ticking;
    private long serviceAt; // uptime of the service start: it must reach startForeground before it stops

    Audio(Shell shell, Context app) {
        this.shell = shell;
        this.app = app;
        am = (AudioManager) app.getSystemService(Context.AUDIO_SERVICE);
        HandlerThread t = new HandlerThread("ombrine-audio", android.os.Process.THREAD_PRIORITY_AUDIO);
        t.start();
        h = new Handler(t.getLooper());
    }

    // ---- opening -------------------------------------------------------------

    /** REQUEST 11: items rate, channels, buffer frames, name; fd the stream socket. */
    void open(int req, int flags, String[] items, FileDescriptor fd) {
        String err = null;
        Out o = null;
        try {
            if (items.length != 4) throw new IllegalArgumentException("bad audio request");
            int rate = Integer.parseInt(items[0]), ch = Integer.parseInt(items[1]), frames = Integer.parseInt(items[2]);
            if (rate < 8000 || rate > 192000 || ch < 1 || ch > 2 || frames < 1 || frames > rate) {
                throw new IllegalArgumentException("bad audio format");
            }
            synchronized (this) {
                if (outs.size() >= MAX_STREAMS) throw new IllegalStateException("too many audio streams");
            }
            o = new Out(fd, rate, ch, frames, flags);
        } catch (Exception e) {
            err = e.getMessage() != null ? e.getMessage() : e.toString();
        }
        if (o == null) {
            Wire.closeQuietly(fd);
            shell.replyError(req, Wire.ERROR, err);
            return;
        }
        synchronized (this) {
            outs.add(o);
            o.bgPaused = !foreground && !o.call;
        }
        shell.reply(req, Wire.OK, new String[]{Integer.toString(o.credit)});
        Thread t = new Thread(o, "ombrine-audio-in");
        t.setPriority(Thread.MAX_PRIORITY);
        t.start();
        update();
    }

    // ---- policy ------------------------------------------------------------------

    /** The activity's lifecycle (MainActivity: 3 started, 2 stopped). */
    void lifecycle(int state) {
        if (state != 2 && state != 3) return;
        synchronized (this) {
            foreground = state == 3;
            for (Out o : outs) o.bgPaused = !foreground && !o.call && !o.audible;
        }
        update();
    }

    void update() {
        h.post(new Runnable() { public void run() { apply(); } });
    }

    /** Recomputes every stream's play state, focus, receiver and service (handler thread). */
    private synchronized void apply() {
        boolean active = false, playing = false, low = false;
        for (Out o : outs) {
            boolean sound = o.audible && !o.userPaused && !o.sysPaused && !o.bgPaused;
            active |= sound;
            boolean play = !o.userPaused && !o.sysPaused && !o.bgPaused && !focusPaused;
            o.setPlaying(play);
            playing |= play;
            low |= play && o.lowLatency;
        }
        long now = SystemClock.uptimeMillis();
        if (active) activeAt = now;
        if (active && !focusHeld) requestFocus();
        boolean idle = !active && now - activeAt >= FOCUS_HOLD_MS;
        if (focusHeld && idle) abandonFocus();
        setNoisyReceiver(!outs.isEmpty());
        if (!foreground && active && !serviceOn) setService(true);
        boolean stopService = serviceOn && (foreground || (!active && now - activeAt >= SERVICE_HOLD_MS));
        if (stopService && now - serviceAt >= 2000) setService(false);
        if ((!active && focusHeld) || serviceOn) {
            h.removeCallbacks(recheck);
            h.postDelayed(recheck, FOCUS_HOLD_MS);
        }
        period = low ? 10 : 20;
        if (playing && !ticking) {
            ticking = true;
            h.post(tick);
        }
    }

    private final Runnable recheck = new Runnable() { public void run() { apply(); } };

    private int period = 20;

    /** Position reports while some track plays. */
    private final Runnable tick = new Runnable() { public void run() {
        Out[] list;
        synchronized (Audio.this) { list = outs.toArray(new Out[0]); }
        boolean any = false;
        for (Out o : list) any |= o.report();
        synchronized (Audio.this) {
            ticking = any;
            if (any) h.postDelayed(this, period);
        }
    }};

    private void requestFocus() {
        if (focusReq == null) {
            focusReq = new AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN)
                    .setAudioAttributes(new AudioAttributes.Builder().setUsage(AudioAttributes.USAGE_MEDIA)
                            .setContentType(AudioAttributes.CONTENT_TYPE_MOVIE).build())
                    .setAcceptsDelayedFocusGain(true)
                    .setWillPauseWhenDucked(false) // the system ducks us
                    .setOnAudioFocusChangeListener(focusListener, h)
                    .build();
        }
        int r = am.requestAudioFocus(focusReq);
        if (r == AudioManager.AUDIOFOCUS_REQUEST_GRANTED) {
            focusHeld = true;
            focusPaused = false;
        } else if (r == AudioManager.AUDIOFOCUS_REQUEST_DELAYED) {
            focusHeld = true; // GAIN follows (a call is going on)
            focusPaused = true;
            for (Out o : outs) o.setPlaying(false);
        }
        // FAILED: play without focus, as before the request
    }

    private void abandonFocus() {
        if (focusReq != null) am.abandonAudioFocusRequest(focusReq);
        focusHeld = false;
        focusPaused = false;
    }

    private final AudioManager.OnAudioFocusChangeListener focusListener = new AudioManager.OnAudioFocusChangeListener() {
        public void onAudioFocusChange(int change) {
            synchronized (Audio.this) {
                switch (change) {
                    case AudioManager.AUDIOFOCUS_GAIN:
                        focusPaused = false;
                        break;
                    case AudioManager.AUDIOFOCUS_LOSS_TRANSIENT:
                        focusPaused = true;
                        break;
                    case AudioManager.AUDIOFOCUS_LOSS:
                        // another app plays for good: our sound stops until the page plays again
                        focusHeld = false;
                        focusPaused = false;
                        for (Out o : outs) if (o.audible) o.sysPaused = true;
                        break;
                    default: // LOSS_TRANSIENT_CAN_DUCK: ducked by the system
                        return;
                }
            }
            apply();
        }
    };

    private final BroadcastReceiver noisy = new BroadcastReceiver() {
        @Override public void onReceive(Context c, Intent i) {
            if (!AudioManager.ACTION_AUDIO_BECOMING_NOISY.equals(i.getAction())) return;
            synchronized (Audio.this) { for (Out o : outs) if (o.audible) o.sysPaused = true; }
            apply();
        }
    };

    private void setNoisyReceiver(boolean on) {
        if (on == noisyOn) return;
        noisyOn = on;
        try {
            if (on) app.registerReceiver(noisy, new IntentFilter(AudioManager.ACTION_AUDIO_BECOMING_NOISY), null, h);
            else app.unregisterReceiver(noisy);
        } catch (RuntimeException e) {
            Log.w(TAG, "noisy receiver", e);
        }
    }

    private void setService(boolean on) {
        Intent it = new Intent(app, PlaybackService.class);
        try {
            if (on) app.startForegroundService(it);
            else app.stopService(it);
            serviceOn = on;
            serviceAt = SystemClock.uptimeMillis();
        } catch (RuntimeException e) { // ForegroundServiceStartNotAllowedException
            Log.w(TAG, "playback service", e);
        }
    }

    private synchronized void remove(Out o) {
        outs.remove(o);
    }

    // ---- one stream ------------------------------------------------------------

    private final class Out implements Runnable {
        final FileDescriptor fd;
        final FileOutputStream os;
        final AudioTrack t;
        final int rate, ch, credit;
        final boolean lowLatency, call;
        final AudioTimestamp ts = new AudioTimestamp();
        final byte[] pos = new byte[8 + 32];

        // guarded by Audio.this
        boolean userPaused, sysPaused, bgPaused, audible;

        // guarded by this (Out)
        private boolean playing, ended;
        private int epoch;
        private long written, consumed, playedBase, played, lag, lastHead;

        Out(FileDescriptor fd, int rate, int ch, int frames, int flags) {
            this.fd = fd;
            this.rate = rate;
            this.ch = ch;
            lowLatency = (flags & LOW_LATENCY) != 0;
            call = (flags & CALL) != 0;
            int mask = ch == 1 ? AudioFormat.CHANNEL_OUT_MONO : AudioFormat.CHANNEL_OUT_STEREO;
            int min = AudioTrack.getMinBufferSize(rate, mask, AudioFormat.ENCODING_PCM_FLOAT);
            if (min <= 0) throw new IllegalStateException("no audio output for " + rate + " Hz");
            int bytes = Math.max(min, frames * 4 * ch);
            AudioTrack.Builder b = new AudioTrack.Builder()
                    .setAudioAttributes(new AudioAttributes.Builder().setUsage(AudioAttributes.USAGE_MEDIA)
                            .setContentType(call ? AudioAttributes.CONTENT_TYPE_SPEECH : AudioAttributes.CONTENT_TYPE_MOVIE).build())
                    .setAudioFormat(new AudioFormat.Builder().setEncoding(AudioFormat.ENCODING_PCM_FLOAT)
                            .setSampleRate(rate).setChannelMask(mask).build())
                    .setTransferMode(AudioTrack.MODE_STREAM)
                    .setBufferSizeInBytes(bytes);
            if (lowLatency) b.setPerformanceMode(AudioTrack.PERFORMANCE_MODE_LOW_LATENCY);
            t = b.build();
            if (t.getState() != AudioTrack.STATE_INITIALIZED) {
                t.release();
                throw new IllegalStateException("audio track not initialized");
            }
            // the browser queues up to what the track holds, no more: the
            // write never blocks for long, and a track only starts once its
            // buffer is full (AudioFlinger's initial fill)
            credit = Math.max(1, Math.min(t.getBufferCapacityInFrames(), rate));
            os = new FileOutputStream(fd);
        }

        /** Starts or pauses the track (Audio.this held). */
        synchronized void setPlaying(boolean on) {
            if (ended || on == playing) return;
            playing = on;
            try {
                if (on) t.play();
                else t.pause();
            } catch (IllegalStateException e) {
                Log.w(TAG, "play state", e);
            }
        }

        /** Updates the counters from the track (this held). */
        private void sample() {
            long head = t.getPlaybackHeadPosition() & 0xffffffffL;
            long d = Math.min((head - lastHead) & 0xffffffffL, written - consumed);
            lastHead = head;
            consumed += d;
            if (playing && t.getTimestamp(ts)) {
                double heard = ts.framePosition + (System.nanoTime() - ts.nanoTime) * (double) rate / 1e9;
                long l = (long) (head - heard);
                if (l >= 0 && l <= rate) lag = l;
                else if (l < 0) lag = 0;
            }
            long p = playedBase + consumed - Math.min(lag, consumed);
            if (p > played) played = p;
        }

        /** Sends a position report; returns whether the track is playing. */
        synchronized boolean report() {
            if (ended) return false;
            sample();
            ByteBuffer b = ByteBuffer.wrap(pos).order(ByteOrder.LITTLE_ENDIAN);
            b.putInt(POS).putInt(32).putInt(epoch).putInt(playing ? 1 : 0).putLong(consumed).putLong(played).putLong(lag);
            try {
                os.write(pos);
            } catch (IOException e) {
                stop();
                return false;
            }
            return playing;
        }

        /** Ends the stream: the reader sees EOF and releases the track. */
        void stop() {
            try { Os.shutdown(fd, OsConstants.SHUT_RDWR); } catch (Exception ignored) { }
        }

        public void run() {
            InputStream in = new FileInputStream(fd);
            byte[] hdr = new byte[8];
            byte[] data = new byte[MAX_PAYLOAD];
            ByteBuffer direct = ByteBuffer.allocateDirect(MAX_PAYLOAD).order(ByteOrder.nativeOrder());
            try {
                while (true) {
                    readFully(in, hdr, 8);
                    ByteBuffer hb = ByteBuffer.wrap(hdr).order(ByteOrder.LITTLE_ENDIAN);
                    int type = hb.getInt(), n = hb.getInt();
                    if (n < 0 || n > MAX_PAYLOAD) throw new IOException("bad audio message length");
                    readFully(in, data, n);
                    switch (type) {
                        case DATA:
                            if (n % (4 * ch) != 0) throw new IOException("bad audio data length");
                            write(direct, data, n);
                            break;
                        case PAUSE:
                        case RESUME:
                            if (n != 0) throw new IOException("bad audio message");
                            synchronized (Audio.this) {
                                userPaused = type == PAUSE;
                                if (!userPaused) sysPaused = false; // the page plays again
                            }
                            update();
                            break;
                        case FLUSH:
                            if (n != 4) throw new IOException("bad audio message");
                            flush(ByteBuffer.wrap(data, 0, 4).order(ByteOrder.LITTLE_ENDIAN).getInt());
                            report();
                            break;
                        case AUDIBLE:
                            if (n != 4) throw new IOException("bad audio message");
                            boolean a = data[0] != 0;
                            synchronized (Audio.this) { audible = a; }
                            update();
                            break;
                        default:
                            throw new IOException("unknown audio message " + type);
                    }
                }
            } catch (EOFException e) {
                // the browser closed the stream
            } catch (Exception e) {
                Log.w(TAG, "stream", e);
            } finally {
                synchronized (this) {
                    ended = true;
                    t.release();
                }
                remove(this);
                Wire.closeQuietly(fd);
                update();
            }
        }

        private void write(ByteBuffer direct, byte[] data, int n) throws IOException {
            direct.clear();
            direct.put(data, 0, n);
            direct.flip();
            long stuck = 0;
            while (direct.hasRemaining()) {
                int w = t.write(direct, direct.remaining(), AudioTrack.WRITE_BLOCKING);
                if (w < 0) throw new IOException("audio track write: " + w); // ERROR_DEAD_OBJECT: the browser reopens
                if (w > 0) {
                    stuck = 0;
                    continue;
                }
                // full while paused: the browser queued more than its credit
                if (stuck == 0) stuck = SystemClock.uptimeMillis();
                else if (SystemClock.uptimeMillis() - stuck > 2000) break; // drop the rest, keep reading
                SystemClock.sleep(2);
            }
            synchronized (this) {
                written += n / (4 * ch);
            }
            report();
        }

        private synchronized void flush(int e) {
            sample();
            boolean was = playing;
            if (was) t.pause();
            t.flush();
            if (was) t.play();
            epoch = e;
            written = consumed = 0;
            playedBase = played;
            lag = 0;
            lastHead = t.getPlaybackHeadPosition() & 0xffffffffL;
        }
    }

    private static void readFully(InputStream in, byte[] b, int n) throws IOException {
        int off = 0;
        while (off < n) {
            int r = in.read(b, off, n - off);
            if (r < 0) throw new EOFException();
            off += r;
        }
    }
}
