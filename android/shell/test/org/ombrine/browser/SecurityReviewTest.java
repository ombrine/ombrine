package org.ombrine.browser;

import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.InetAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.nio.ByteBuffer;
import java.util.Collections;
import java.util.List;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicInteger;

/**
 * Host JDK security regression tests for MediaServer and Intents
 * (AND-SR-01, AND-SR-02, AND-SR-03, AND-SR-05, AND-SR-07).
 *
 *   javac -source 8 -target 8 -d OUT \
 *     android/shell/src/org/ombrine/browser/Shares.java \
 *     android/shell/src/org/ombrine/browser/Intents.java \
 *     android/shell/src/org/ombrine/browser/MediaProto.java \
 *     android/shell/src/org/ombrine/browser/MediaServer.java \
 *     android/shell/test/org/ombrine/browser/SecurityReviewTest.java
 *   java -cp OUT org.ombrine.browser.SecurityReviewTest
 */
public final class SecurityReviewTest {
    private static int failures;

    private static void check(boolean ok, String what) {
        if (!ok) {
            failures++;
            System.out.println("FAIL: " + what);
        }
    }

    private static void sendFrame(OutputStream out, MediaProto.Writer w) throws IOException {
        byte[] len = new byte[4];
        int n = w.n;
        len[0] = (byte) n;
        len[1] = (byte) (n >> 8);
        len[2] = (byte) (n >> 16);
        len[3] = (byte) (n >> 24);
        out.write(len);
        out.write(w.b, 0, n);
        out.flush();
    }

    private static void readFully(InputStream in, byte[] b, int n) throws IOException {
        int p = 0;
        while (p < n) {
            int k = in.read(b, p, n - p);
            if (k < 0) throw new IOException("eof");
            p += k;
        }
    }

    private static int[] readReplyStatus(InputStream in) throws IOException {
        byte[] len = new byte[4];
        readFully(in, len, 4);
        int n = (len[0] & 0xff) | ((len[1] & 0xff) << 8) | ((len[2] & 0xff) << 16) | ((len[3] & 0xff) << 24);
        byte[] buf = new byte[n];
        readFully(in, buf, n);
        MediaProto.Reader r = new MediaProto.Reader(buf, 0, n);
        MediaProto.Header h = MediaProto.header(r);
        long st = r.u32();
        return new int[]{(int) h.token, (int) st};
    }

    private static MediaProto.Writer helloMsg(int tok) {
        MediaProto.Writer w = new MediaProto.Writer();
        w.u16(MediaProto.OP_HELLO).u16(0).u32(tok).u32(0).u32(MediaProto.NO_CHANNEL);
        w.u32(MediaProto.VERSION).u32(1).u64(MediaProto.MIN_CHANNEL).u64(0);
        return w;
    }

    private static MediaProto.Writer openDecoderMsg(int tok, int session, String codec) {
        MediaProto.Writer w = new MediaProto.Writer();
        w.u16(MediaProto.OP_OPEN_DECODER).u16(0).u32(tok).u32(session).u32(MediaProto.NO_CHANNEL);
        w.str("mediacodec").i64(MediaProto.ACCEL_HARDWARE).str(codec)
                .i64(-1).i64(-1).i64(8).i64(1280).i64(720).bool(false)
                .i64(1).i64(1280).i64(720).i64(1280L * 720).bool(false).bool(false).bool(false)
                .u32(0);
        return w;
    }

    private static MediaProto.Writer probeMsg(int tok) {
        MediaProto.Writer w = new MediaProto.Writer();
        w.u16(MediaProto.OP_PROBE).u16(0).u32(tok).u32(0).u32(MediaProto.NO_CHANNEL);
        return w;
    }

    /** Connects a loopback socket pair (thread-safe across multiple writer threads). */
    private static Socket[] socketPair() throws IOException {
        try (ServerSocket ss = new ServerSocket(0, 1, InetAddress.getLoopbackAddress())) {
            Socket client = new Socket(InetAddress.getLoopbackAddress(), ss.getLocalPort());
            Socket server = ss.accept();
            client.setSoTimeout(5000);
            server.setSoTimeout(5000);
            return new Socket[]{client, server};
        }
    }

    /**
     * AND-SR-01: Failed OP_OPEN_DECODER calls must not leak session slots or
     * threads in MediaServer. After MAX_SESSIONS + 8 failed opens (without
     * OP_CLOSE, matching remote.Client), a valid open must still succeed.
     */
    private static void testFailedOpenDoesNotLeakSessions() throws Exception {
        Socket[] pair = socketPair();
        final Socket client = pair[0], server = pair[1];
        try {
            MediaServer.Backend backend = new MediaServer.Backend() {
                @Override public String name() { return "mediacodec"; }
                @Override public List<MediaProto.Cap> probe() { return Collections.emptyList(); }
                @Override public MediaServer.Decoder open(MediaProto.OpenDecoder o) throws MediaServer.Fail {
                    if (!MediaProto.H264.equals(o.codec)) {
                        throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "unsupported codec");
                    }
                    return new MediaServer.Decoder() {
                        @Override public void decode(ByteBuffer chan, MediaProto.Sample s, MediaServer.Out out) {}
                        @Override public void more(MediaServer.Out out) {}
                        @Override public void flush(boolean discard, MediaServer.Out out) {}
                        @Override public void setSurfaceLayer(int layerID) {}
                        @Override public void present(long frameID, boolean render, long delayNs) {}
                        @Override public void close() {}
                    };
                }
            };

            final MediaServer srv = new MediaServer(server.getInputStream(), server.getOutputStream(),
                    ByteBuffer.allocate((int) MediaProto.MIN_CHANNEL), false, backend, new Runnable() { public void run() {} });
            Thread t = new Thread(new Runnable() { public void run() { srv.serve(); } }, "srv-leak-test");
            t.start();

            OutputStream c2s = client.getOutputStream();
            InputStream s2c = client.getInputStream();

            sendFrame(c2s, helloMsg(1));
            int[] r = readReplyStatus(s2c);
            check(r[1] == MediaProto.ST_OK, "hello status " + r[1]);

            int tries = MediaServer.MAX_SESSIONS + 8;
            for (int i = 1; i <= tries; i++) {
                sendFrame(c2s, openDecoderMsg(10 + i, i, MediaProto.HEVC));
                r = readReplyStatus(s2c);
                check(r[1] == MediaProto.ST_UNSUPPORTED,
                        "failed open #" + i + " got status " + r[1] + ", want ST_UNSUPPORTED (" + MediaProto.ST_UNSUPPORTED + ")");
            }

            // Now open a valid H.264 decoder: must succeed (ST_OK), not ST_PROTOCOL ("too many decoders").
            sendFrame(c2s, openDecoderMsg(999, 999, MediaProto.H264));
            r = readReplyStatus(s2c);
            check(r[1] == MediaProto.ST_OK, "valid open after failed opens got status " + r[1] + ", want ST_OK");

            client.close();
            t.join(5000);
        } finally {
            try { client.close(); } catch (IOException ignored) {}
            try { server.close(); } catch (IOException ignored) {}
        }
    }

    /**
     * AND-SR-07: Burst of OP_PROBE requests must not spawn an unbounded number
     * of concurrent media-probe threads.
     */
    private static void testProbeThreadBounded() throws Exception {
        Socket[] pair = socketPair();
        final Socket client = pair[0], server = pair[1];
        try {
            final CountDownLatch probeStarted = new CountDownLatch(1);
            final CountDownLatch releaseProbe = new CountDownLatch(1);
            final AtomicInteger peakProbeThreads = new AtomicInteger();

            MediaServer.Backend backend = new MediaServer.Backend() {
                @Override public String name() { return "mediacodec"; }
                @Override public List<MediaProto.Cap> probe() {
                    probeStarted.countDown();
                    try { releaseProbe.await(2, TimeUnit.SECONDS); } catch (InterruptedException ignored) {}
                    return Collections.emptyList();
                }
                @Override public MediaServer.Decoder open(MediaProto.OpenDecoder o) throws MediaServer.Fail {
                    throw new MediaServer.Fail(MediaProto.ST_UNSUPPORTED, "none");
                }
            };

            final MediaServer srv = new MediaServer(server.getInputStream(), server.getOutputStream(),
                    ByteBuffer.allocate((int) MediaProto.MIN_CHANNEL), false, backend, new Runnable() { public void run() {} });
            Thread t = new Thread(new Runnable() { public void run() { srv.serve(); } }, "srv-probe-test");
            t.start();

            OutputStream c2s = client.getOutputStream();
            InputStream s2c = client.getInputStream();

            sendFrame(c2s, helloMsg(1));
            readReplyStatus(s2c);

            int burst = 16;
            for (int i = 0; i < burst; i++) {
                sendFrame(c2s, probeMsg(100 + i));
            }
            probeStarted.await(2, TimeUnit.SECONDS);
            Thread.sleep(50);
            int probeThreads = 0;
            for (Thread th : Thread.getAllStackTraces().keySet()) {
                if ("media-probe".equals(th.getName())) probeThreads++;
            }
            peakProbeThreads.set(probeThreads);
            releaseProbe.countDown();

            for (int i = 0; i < burst; i++) {
                int[] r = readReplyStatus(s2c);
                check(r[1] == MediaProto.ST_OK, "probe reply #" + i + " status " + r[1]);
            }
            check(peakProbeThreads.get() <= 1, "spawned " + peakProbeThreads.get() + " concurrent media-probe threads, want <= 1");

            client.close();
            t.join(5000);
        } finally {
            try { client.close(); } catch (IOException ignored) {}
            try { server.close(); } catch (IOException ignored) {}
        }
    }

    /** AND-SR-02, AND-SR-03, AND-SR-05: Intents URL, notification token, and open-type checks. */
    private static void testIntentsValidation() {
        // Valid URLs
        check("https://example.com/a?b=1#c".equals(Intents.validWebURL("https://example.com/a?b=1#c")), "valid https");
        check("http://[::1]:8080/x".equals(Intents.validWebURL("http://[::1]:8080/x")), "valid ipv6");
        check("HTTPS://Example.COM/path".equals(Intents.validWebURL("HTTPS://Example.COM/path")), "uppercase scheme");

        // Invalid / hostile URLs
        String[] badURLs = {
                null, "", "javascript:alert(1)", "file:///etc/passwd", "intent://x#Intent;end",
                "http:example.com", "http:///etc/passwd", "http://", "http://:80/foo", "https://:443/",
                "http://user:pass@bank.com/", "http://user@bank.com/", "http://@bank.com/",
                "http://evil.com\\@bank.com/", "http://example.com/a\u0000b", "http://example.com/a b",
                "http://example.com/\n", "http://example.com:99999/", "http://example.com:abc/",
                "http://[::1/", "http://[]/", "http://a:1:2/"
        };
        for (String u : badURLs) {
            check(Intents.validWebURL(u) == null, "accepted bad URL: " + u);
        }
        StringBuilder huge = new StringBuilder("https://example.com/");
        for (int i = 0; i < 4100; i++) huge.append('a');
        check(Intents.validWebURL(huge.toString()) == null, "accepted oversized URL");

        // Notification token checks
        String tok = "0123456789abcdef0123456789abcdef";
        check(Intents.validNotifyToken(tok, tok), "matching notify token");
        check(!Intents.validNotifyToken(tok, null), "null notify token");
        check(!Intents.validNotifyToken(tok, ""), "empty notify token");
        check(!Intents.validNotifyToken(tok, "0123456789abcdef0123456789abcde0"), "wrong notify token");
        check(!Intents.validNotifyToken("", ""), "empty expected token");

        // Open-file type checks
        check(Intents.blockedOpenType("application/vnd.android.package-archive", "app.bin"), "apk MIME blocked");
        check(Intents.blockedOpenType("application/octet-stream", "app.apk"), "apk ext blocked");
        check(Intents.blockedOpenType("application/octet-stream", "APP.AAB"), "aab ext blocked");
        check(Intents.blockedOpenType("*/*", "doc.pdf"), "wildcard MIME blocked");
        check(Intents.blockedOpenType("image/*", "a.png"), "subtype wildcard blocked");
        check(Intents.blockedOpenType("text/plain; charset=utf-8", "a.txt"), "params in MIME blocked");
        check(Intents.blockedOpenType("text/plain\r\n", "a.txt"), "CRLF in MIME blocked");
        check(!Intents.blockedOpenType("application/pdf", "report.pdf"), "pdf allowed");
        check(!Intents.blockedOpenType("image/png", "photo.png"), "png allowed");

        // Text clipping without splitting surrogate pairs
        String sur = "ab\uD83D\uDE00cd"; // length 6: a, b, high, low, c, d
        check("ab".equals(Intents.clipText(sur, 3)), "clipText must not leave lone high surrogate");
        check("ab\uD83D\uDE00".equals(Intents.clipText(sur, 4)), "clipText keeps complete surrogate pair");
    }

    public static void main(String[] args) throws Exception {
        testFailedOpenDoesNotLeakSessions();
        testProbeThreadBounded();
        testIntentsValidation();
        if (failures > 0) {
            System.out.println(failures + " failure(s)");
            System.exit(1);
        }
        System.out.println("ok SecurityReviewTest");
    }
}
