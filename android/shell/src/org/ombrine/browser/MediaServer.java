package org.ombrine.browser;

import java.io.EOFException;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.nio.ByteBuffer;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.concurrent.ArrayBlockingQueue;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;

/**
 * The server side of the media helper protocol for a decode-only helper
 * (MediaService): the Java counterpart of remote.Serve. It reads requests
 * from the browser's stream socket, runs each decoder session's requests
 * in order on its own thread, and writes decoded frames into the request's
 * shared memory channel. Codecs come from a {@link Backend}; this class
 * knows nothing about MediaCodec, so it runs on a plain JDK too (tests).
 *
 * The browser is trusted more than the codec, but its requests are still
 * checked like untrusted input: bounded reads, bounded queues, at most
 * {@link #MAX_SESSIONS} decoders, and every exception is caught and
 * answered with an error status.
 */
final class MediaServer {
    /** Decoder factory and capability probe. */
    interface Backend {
        /** The backend name the browser's proxy uses ("mediacodec"). */
        String name();

        /** Capabilities, or throws with a reason (probed once). */
        List<MediaProto.Cap> probe() throws Exception;

        /** Opens a decoder; throws {@link Fail} with a status when it cannot. */
        Decoder open(MediaProto.OpenDecoder o) throws Fail;
    }

    /** One decoder session. Calls come from one thread at a time. */
    interface Decoder {
        /** Queues a sample (data at chan[0..len)) and collects ready frames into out. */
        void decode(ByteBuffer chan, MediaProto.Sample s, Out out) throws Fail;

        /** Frames the last call left pending. */
        void more(Out out) throws Fail;

        /** Returns (discard: drops) every held frame; the next sample is a key frame. */
        void flush(boolean discard, Out out) throws Fail;

        /** Switches between ByteBuffer mode (0) and Surface layer (>0). */
        void setSurfaceLayer(int layerID) throws Fail;

        /** Presents or drops a held surface output buffer (may be called concurrently with decode). */
        void present(long frameID, boolean render, long delayNs);

        void close();
    }

    /** A failure with a protocol status. */
    static final class Fail extends Exception {
        final int status;

        Fail(int status, String msg) {
            super(msg);
            this.status = status;
        }
    }

    /** Where a call writes its frames: the request's channel. */
    static final class Out {
        final ByteBuffer chan; // position 0, limit = capacity = channel size
        final List<MediaProto.Frame> frames = new ArrayList<>();
        int off;
        boolean more;
        boolean surface;

        Out(ByteBuffer chan) { this.chan = chan; }

        /** Room for another frame descriptor in this reply. */
        boolean full() { return frames.size() >= MediaProto.MAX_FRAMES; }

        /** Whether n more bytes fit after the frames written so far. */
        boolean fits(long n) { return n >= 0 && off + n <= chan.capacity(); }

        /** Records a frame just written at off (n bytes) and advances. */
        void add(int w, int h, long n, long pts, long dur) {
            MediaProto.Frame f = new MediaProto.Frame();
            f.width = w;
            f.height = h;
            f.offset = off;
            f.pts = pts;
            f.dur = dur;
            frames.add(f);
            off += (int) ((n + 63) & ~63L);
        }

        /** Records a surface-mode frame (zero shm copy). */
        void addSurface(int w, int h, long frameID, long pts, long dur) {
            surface = true;
            MediaProto.Frame f = new MediaProto.Frame();
            f.width = w;
            f.height = h;
            f.frameID = frameID;
            f.pts = pts;
            f.dur = dur;
            frames.add(f);
        }
    }

    static final int MAX_SESSIONS = 32;
    private static final int QUEUE = 8;

    private final InputStream in;
    private final OutputStream out;
    private final ByteBuffer shm;
    private final boolean allowTest;
    private final Backend backend;
    private final Runnable crash;

    private final Object sendLock = new Object();
    private boolean hung;
    private int channels;
    private long chanSize;

    private final Map<Long, Session> sessions = new HashMap<>();
    // Bounded single-thread executor for OP_PROBE so a burst cannot spawn
    // unbounded threads while the first MediaCodecList scan runs.
    private final ThreadPoolExecutor probeExec = new ThreadPoolExecutor(1, 1, 0, TimeUnit.SECONDS,
            new ArrayBlockingQueue<Runnable>(16),
            new java.util.concurrent.ThreadFactory() {
                @Override public Thread newThread(Runnable r) {
                    Thread t = new Thread(r, "media-probe");
                    t.setDaemon(true);
                    return t;
                }
            });
    private final Object probeLock = new Object();
    private boolean probed;
    private List<MediaProto.Cap> caps;
    private String probeErr;

    /**
     * @param shm the shared region (position 0, capacity its size)
     * @param crash called for TEST_CRASH and when a handler throws an Error:
     *              the service process exits
     */
    MediaServer(InputStream in, OutputStream out, ByteBuffer shm, boolean allowTest, Backend backend, Runnable crash) {
        this.in = in;
        this.out = out;
        this.shm = shm;
        this.allowTest = allowTest;
        this.backend = backend;
        this.crash = crash;
    }

    /** Serves until the socket closes or the browser breaks the framing. */
    void serve() {
        byte[] buf = new byte[MediaProto.MAX_MESSAGE];
        byte[] len = new byte[4];
        try {
            while (true) {
                readFully(len, 4);
                long n = (len[0] & 0xffL) | (len[1] & 0xffL) << 8 | (len[2] & 0xffL) << 16 | (len[3] & 0xffL) << 24;
                if (n > MediaProto.MAX_MESSAGE) return; // framing broken: hang up
                readFully(buf, (int) n);
                MediaProto.Reader r = new MediaProto.Reader(buf, 0, (int) n);
                MediaProto.Header h = n < MediaProto.HEADER ? null : MediaProto.header(r);
                if (h == null) continue; // not answerable: no trustworthy token
                if (h.op == MediaProto.OP_HELLO) {
                    hello(h, r);
                    continue;
                }
                if (chanSize == 0) {
                    send(MediaProto.reply(h, MediaProto.ST_PROTOCOL, "no hello"));
                    continue;
                }
                if (h.op == MediaProto.OP_RELEASE) continue; // no arena frames here
                dispatch(h, buf, (int) n);
            }
        } catch (IOException e) {
            // the browser closed the socket or died
        } catch (RuntimeException e) {
            // a bug on our side, never expected: treat it as a protocol
            // error and hang up (the browser restarts the service)
        } finally {
            shutdown();
        }
    }

    private void readFully(byte[] b, int n) throws IOException {
        for (int p = 0; p < n; ) {
            int k = in.read(b, p, n - p);
            if (k < 0) throw new EOFException();
            p += k;
        }
    }

    void send(MediaProto.Writer w) {
        if (w.n > MediaProto.MAX_MESSAGE) return;
        synchronized (sendLock) {
            if (hung) return;
            byte[] m = new byte[4 + w.n];
            m[0] = (byte) w.n;
            m[1] = (byte) (w.n >> 8);
            m[2] = (byte) (w.n >> 16);
            m[3] = (byte) (w.n >> 24);
            System.arraycopy(w.b, 0, m, 4, w.n);
            try {
                out.write(m);
                out.flush();
            } catch (IOException e) {
                // the reader sees the closed socket and shuts down
            }
        }
    }

    /** Stops answering (TEST_HANG; also the dumpsys injection). */
    void hang() {
        synchronized (sendLock) { hung = true; }
    }

    private void hello(MediaProto.Header h, MediaProto.Reader r) {
        long ver = r.u32();
        long ch = r.u32();
        long size = r.u64();
        long arena = r.u64();
        if (!r.done() || ver != MediaProto.VERSION || ch < 1 || ch > MediaProto.MAX_CHANNELS
                || size < MediaProto.MIN_CHANNEL || size > MediaProto.MAX_CHANNEL || arena < 0
                || arena > MediaProto.MAX_ARENA || arena % MediaProto.ARENA_ALIGN != 0
                || ch * size + arena > shm.capacity() || chanSize != 0) {
            send(MediaProto.reply(h, MediaProto.ST_PROTOCOL, "bad hello"));
            return;
        }
        channels = (int) ch;
        chanSize = size;
        send(MediaProto.reply(h, MediaProto.ST_OK, ""));
    }

    /** The request's channel as a buffer at position 0, or null. */
    private ByteBuffer channel(MediaProto.Header h) {
        if (h.channel >= channels) return null;
        ByteBuffer b = shm.duplicate();
        int off = (int) (h.channel * chanSize);
        b.limit(off + (int) chanSize);
        b.position(off);
        return b.slice();
    }

    private void dispatch(final MediaProto.Header h, byte[] buf, int n) {
        // the rest of the message, copied: buf is reused for the next one
        int bodyOff = MediaProto.HEADER;
        final byte[] body = new byte[n - bodyOff];
        System.arraycopy(buf, bodyOff, body, 0, body.length);
        final MediaProto.Reader r = new MediaProto.Reader(body, 0, body.length);
        switch (h.op) {
            case MediaProto.OP_PING:
                send(MediaProto.reply(h, r.done() ? MediaProto.ST_OK : MediaProto.ST_PROTOCOL, ""));
                return;
            case MediaProto.OP_PROBE:
                if (!r.done()) {
                    send(MediaProto.reply(h, MediaProto.ST_PROTOCOL, ""));
                    return;
                }
                try {
                    probeExec.execute(new Runnable() { public void run() { probe(h); } });
                } catch (RejectedExecutionException e) {
                    send(MediaProto.reply(h, MediaProto.ST_PROTOCOL, "probe queue full"));
                }
                return;
            case MediaProto.OP_TEST: {
                long kind = r.u32();
                if (!allowTest || !r.done()) {
                    send(MediaProto.reply(h, MediaProto.ST_UNSUPPORTED, "test ops disabled"));
                    return;
                }
                if (kind == MediaProto.TEST_CRASH) crash.run();
                else if (kind == MediaProto.TEST_HANG) hang();
                else if (kind == MediaProto.TEST_PANIC) {
                    Thread p = new Thread(new Runnable() { public void run() {
                        throw new IllegalStateException("media service: injected panic");
                    }}, "media-panic");
                    p.start();
                }
                return;
            }
            case MediaProto.OP_OPEN_DECODER: {
                Session s = null;
                synchronized (sessions) {
                    if (h.session != 0 && !sessions.containsKey(h.session) && sessions.size() < MAX_SESSIONS) {
                        s = new Session(h.session);
                        sessions.put(h.session, s);
                    }
                }
                if (s == null) {
                    send(MediaProto.reply(h, MediaProto.ST_PROTOCOL, "bad session id or too many decoders"));
                    return;
                }
                s.submit(h, r);
                return;
            }
            case MediaProto.OP_OPEN_ENCODER:
                send(MediaProto.reply(h, MediaProto.ST_UNSUPPORTED, "no encoders in the Android media service"));
                return;
            case MediaProto.OP_PRESENT: {
                // One-way: dispatched directly (never behind a decode waiting
                // for a free output buffer in session.exec).
                MediaProto.Present p = MediaProto.readPresent(r);
                if (!r.done()) return;
                Session s;
                synchronized (sessions) { s = sessions.get(h.session); }
                if (s != null) s.present(p);
                return;
            }
            default: {
                Session s;
                synchronized (sessions) {
                    s = sessions.get(h.session);
                    if (s != null && h.op == MediaProto.OP_CLOSE) sessions.remove(h.session);
                }
                if (s == null) {
                    send(MediaProto.reply(h, MediaProto.ST_CLOSED, "no such session"));
                    return;
                }
                boolean queued = s.submit(h, r);
                if (h.op == MediaProto.OP_CLOSE) {
                    s.exec.shutdown();
                    if (!queued) s.closeLater();
                }
            }
        }
    }

    private void probe(MediaProto.Header h) {
        List<MediaProto.Cap> list;
        String err;
        synchronized (probeLock) {
            if (!probed) {
                probed = true;
                try {
                    caps = backend.probe();
                    if (caps == null || caps.isEmpty()) {
                        caps = new ArrayList<>();
                        probeErr = "no usable video decoders";
                    }
                } catch (Throwable e) {
                    caps = new ArrayList<>();
                    probeErr = "probe failed: " + e;
                }
            }
            list = caps;
            err = probeErr;
        }
        MediaProto.Writer w = MediaProto.reply(h, MediaProto.ST_OK, "");
        MediaProto.writeProbe(w, backend.name(), err, list);
        send(w);
    }

    /** One decoder: its requests run in order on one thread. */
    private final class Session {
        final long id;
        final ThreadPoolExecutor exec = new ThreadPoolExecutor(1, 1, 0, TimeUnit.SECONDS,
                new ArrayBlockingQueue<Runnable>(QUEUE));
        volatile Decoder dec;

        Session(long id) { this.id = id; }

        void present(MediaProto.Present p) {
            Decoder d = dec;
            if (d != null) {
                try {
                    d.present(p.frameID, p.render, p.delayNs);
                } catch (RuntimeException e) {
                    System.err.println("ombrine-media: present session " + id + ": " + e);
                }
            }
        }

        boolean submit(final MediaProto.Header h, final MediaProto.Reader r) {
            try {
                exec.execute(new Runnable() { public void run() { run1(h, r); } });
                return true;
            } catch (RejectedExecutionException e) {
                send(MediaProto.reply(h, MediaProto.ST_PROTOCOL, "session queue full"));
                return false;
            }
        }

        /** Closes the decoder once the queued requests ran (a CLOSE that did not fit the queue). */
        void closeLater() {
            Thread t = new Thread(new Runnable() { public void run() {
                try { exec.awaitTermination(10, TimeUnit.SECONDS); } catch (InterruptedException ignored) { }
                close();
            }}, "media-close");
            t.setDaemon(true);
            t.start();
        }

        private void run1(MediaProto.Header h, MediaProto.Reader r) {
            try {
                handle(h, r);
            } catch (Fail f) {
                if (f.status != MediaProto.ST_UNSUPPORTED || h.op != MediaProto.OP_OPEN_DECODER) {
                    System.err.println("ombrine-media: op " + h.op + " session " + id + ": status " + f.status + ": " + f.getMessage());
                }
                send(MediaProto.reply(h, f.status, f.getMessage()));
            } catch (RuntimeException e) {
                // MediaCodec state errors and the like: report; the browser
                // retries at a later key frame (a transient failure)
                System.err.println("ombrine-media: op " + h.op + " session " + id + ": " + e);
                send(MediaProto.reply(h, MediaProto.ST_INTERNAL, String.valueOf(e)));
            } catch (Throwable e) {
                // an Error (out of memory, ...): the process state is not
                // trustworthy any more; the browser restarts the service
                send(MediaProto.reply(h, MediaProto.ST_INTERNAL, "fatal: " + e));
                crash.run();
            }
        }

        private void handle(MediaProto.Header h, MediaProto.Reader r) throws Fail {
            switch (h.op) {
                case MediaProto.OP_OPEN_DECODER: {
                    try {
                        boolean hasSurface = (h.flags & MediaProto.FLAG_SURFACE) != 0;
                        MediaProto.OpenDecoder o = MediaProto.readOpenDecoder(r, hasSurface);
                        if (!r.done()) throw new Fail(MediaProto.ST_PROTOCOL, "open decoder");
                        if (!backend.name().equals(o.backend)) throw new Fail(MediaProto.ST_UNSUPPORTED, "no backend " + o.backend);
                        dec = backend.open(o);
                        send(MediaProto.reply(h, MediaProto.ST_OK, ""));
                    } catch (Fail | RuntimeException | Error e) {
                        // remote.Client does not send OP_CLOSE after a failed
                        // open: release the session slot and its worker thread.
                        synchronized (sessions) {
                            if (sessions.get(id) == this) sessions.remove(id);
                        }
                        exec.shutdown();
                        throw e;
                    }
                    return;
                }
                case MediaProto.OP_SET_SURFACE: {
                    int layerID = (int) r.u32();
                    if (!r.done() || dec == null) throw new Fail(MediaProto.ST_PROTOCOL, "set surface");
                    dec.setSurfaceLayer(layerID);
                    send(MediaProto.reply(h, MediaProto.ST_OK, ""));
                    return;
                }
                case MediaProto.OP_DECODE: {
                    MediaProto.Sample s = MediaProto.readSample(r, chanSize);
                    ByteBuffer ch = channel(h);
                    if (!r.done() || ch == null || dec == null || s.len == 0) throw new Fail(MediaProto.ST_PROTOCOL, "decode");
                    Out o = new Out(ch);
                    dec.decode(ch, s, o);
                    frames(h, o);
                    return;
                }
                case MediaProto.OP_MORE: {
                    ByteBuffer ch = channel(h);
                    if (!r.done() || ch == null || dec == null) throw new Fail(MediaProto.ST_PROTOCOL, "more");
                    Out o = new Out(ch);
                    dec.more(o);
                    frames(h, o);
                    return;
                }
                case MediaProto.OP_FLUSH: {
                    boolean discard = r.bool();
                    if (!r.done() || dec == null) throw new Fail(MediaProto.ST_PROTOCOL, "flush");
                    if (discard) {
                        dec.flush(true, null);
                        send(MediaProto.reply(h, MediaProto.ST_OK, ""));
                        return;
                    }
                    ByteBuffer ch = channel(h);
                    if (ch == null) throw new Fail(MediaProto.ST_PROTOCOL, "flush channel");
                    Out o = new Out(ch);
                    dec.flush(false, o);
                    frames(h, o);
                    return;
                }
                case MediaProto.OP_CLOSE:
                    close();
                    send(MediaProto.reply(h, MediaProto.ST_OK, ""));
                    return;
                default:
                    throw new Fail(MediaProto.ST_PROTOCOL, "unexpected op " + h.op);
            }
        }

        private void frames(MediaProto.Header h, Out o) {
            if (o.surface) {
                MediaProto.Writer w = MediaProto.replyFlags(h, MediaProto.FLAG_SURFACE_FRAMES, MediaProto.ST_OK, "");
                MediaProto.writeSurfaceFrames(w, o.frames, o.more);
                send(w);
                return;
            }
            MediaProto.Writer w = MediaProto.reply(h, MediaProto.ST_OK, "");
            MediaProto.writeFrames(w, o.frames, o.more);
            send(w);
        }

        void close() {
            if (dec != null) {
                try { dec.close(); } catch (Throwable ignored) { }
                dec = null;
            }
        }
    }

    private void shutdown() {
        probeExec.shutdownNow();
        List<Session> list;
        synchronized (sessions) {
            list = new ArrayList<>(sessions.values());
            sessions.clear();
        }
        for (final Session s : list) {
            try {
                s.exec.execute(new Runnable() { public void run() { s.close(); } });
            } catch (RejectedExecutionException e) {
                // queue full: the process exits anyway
            }
            s.exec.shutdown();
        }
        for (Session s : list) {
            try { s.exec.awaitTermination(2, TimeUnit.SECONDS); } catch (InterruptedException ignored) { }
        }
    }
}
