package org.ombrine.browser;

import java.io.FileDescriptor;
import java.io.IOException;
import java.io.InputStream;
import java.nio.ByteBuffer;
import java.nio.ByteOrder;
import java.nio.charset.StandardCharsets;
import java.util.ArrayDeque;

import android.net.LocalSocket;
import android.system.Os;

/**
 * The shell/browser socket protocol: framing, payload encoding and the
 * message numbers. The specification is android/PROTOCOL.md; the Go side
 * is platform/android/wire.go. Keep the three in step.
 */
final class Wire {
    private Wire() {}

    static final int VERSION = 1;
    static final int HEADER = 12;
    static final int MAX_PAYLOAD = 1 << 20;
    static final int MAX_FDS = 8;
    static final int MAX_QUEUED_FDS = 32;

    // shell -> browser
    static final int S_HELLO = 1, S_CONFIG = 2, S_TOUCH = 3, S_KEY = 4, S_COMMIT = 5, S_COMPOSE = 6,
            S_FINISH = 7, S_DELETE = 8, S_ACTION = 9, S_SELECT = 10, S_REGION = 11, S_ACK = 12,
            S_BACK = 13, S_LIFECYCLE = 14, S_TRIM = 15, S_INTENT = 16, S_REPLY = 17, S_NETWORK = 18,
            S_NOTIFY_EVENT = 19, S_LOCALES = 20, S_OOM_ADJ = 21, S_DEBUG = 22;

    // browser -> shell
    static final int G_HELLO = 101, G_BUFFERS = 102, G_FRAME = 103, G_TITLE = 104, G_TEXT_INPUT = 105,
            G_CLIP_SET = 106, G_REQUEST = 107, G_OPEN_URI = 108, G_SHARE = 109, G_NOTIFY = 110,
            G_NOTIFY_DONE = 111, G_FULLSCREEN = 112, G_LOG = 113, G_MOVE_TO_BACK = 114, G_HAPTIC = 115,
            G_OPEN_FILE = 116, G_VIDEO_LAYERS = 117, G_SECURE = 118;

    // REQUEST kinds
    static final int REQ_CLIPBOARD = 1, REQ_OPEN_FILES = 2, REQ_CREATE = 3, REQ_PROTECT = 4,
            REQ_UNPROTECT = 5, REQ_DOWNLOAD = 6, REQ_DEFAULT_BROWSER = 7, REQ_OPEN_FILE = 8,
            REQ_MEDIA = 9, REQ_MEDIA_STOP = 10, REQ_AUDIO = 11,
            REQ_CAPTURE_DEVICES = 12, REQ_CAPTURE_PERM = 13, REQ_AUDIO_CAPTURE = 14, REQ_VIDEO_CAPTURE = 15;

    // REPLY statuses
    static final int OK = 0, CANCELLED = 1, ERROR = 2, NOT_FOUND = 3;

    /** Payload builder (big-endian). */
    static final class Enc {
        private ByteBuffer b = ByteBuffer.allocate(64).order(ByteOrder.BIG_ENDIAN);

        private void room(int n) {
            if (b.remaining() < n) {
                ByteBuffer nb = ByteBuffer.allocate(Math.max(b.capacity() * 2, b.position() + n)).order(ByteOrder.BIG_ENDIAN);
                b.flip();
                nb.put(b);
                b = nb;
            }
        }

        Enc u32(int v) { room(4); b.putInt(v); return this; }
        Enc f32(float v) { room(4); b.putFloat(v); return this; }

        /** A length-prefixed string, clipped to keep the message under MAX_PAYLOAD. */
        Enc str(String s) { return bytes(s == null ? new byte[0] : s.getBytes(StandardCharsets.UTF_8)); }

        Enc bytes(byte[] v) {
            int max = MAX_PAYLOAD - b.position() - 4;
            if (max < 0) return this;
            int n = Math.min(v.length, max);
            // do not cut a UTF-8 sequence (harmless for binary data: the
            // only binary items are small keys and blobs)
            while (n > 0 && n < v.length && (v[n] & 0xc0) == 0x80) n--;
            room(4 + n);
            b.putInt(n);
            b.put(v, 0, n);
            return this;
        }

        byte[] done() {
            byte[] out = new byte[b.position()];
            System.arraycopy(b.array(), 0, out, 0, out.length);
            return out;
        }
    }

    /** Payload reader; any overrun throws (the message is then ignored). */
    static final class Dec {
        private final ByteBuffer b;

        Dec(byte[] p) { b = ByteBuffer.wrap(p).order(ByteOrder.BIG_ENDIAN); }

        int u32() { return b.getInt(); }

        String str(int max) {
            byte[] v = bytes(max);
            return new String(v, StandardCharsets.UTF_8);
        }

        byte[] bytes(int max) {
            int n = b.getInt();
            if (n < 0 || n > max || n > b.remaining()) throw new IllegalArgumentException("bad string length " + n);
            byte[] v = new byte[n];
            b.get(v);
            return v;
        }
    }

    /** One received message. */
    static final class Msg {
        final int type;
        final byte[] payload;
        final FileDescriptor[] fds;

        Msg(int type, byte[] payload, FileDescriptor[] fds) {
            this.type = type;
            this.payload = payload;
            this.fds = fds;
        }
    }

    /**
     * Reads messages from the socket. Each read() of the socket's raw
     * stream is one recvmsg, and the fds it brought are queued right
     * after it (LocalSocket keeps only the last read's fds), so they are
     * matched to messages in order.
     */
    static final class Reader {
        private final LocalSocket sock;
        private final InputStream in;
        private final ArrayDeque<FileDescriptor> fdq = new ArrayDeque<>();
        private byte[] buf = new byte[1 << 16];
        private int start, end;

        Reader(LocalSocket sock) throws IOException {
            this.sock = sock;
            this.in = sock.getInputStream();
        }

        private void fill() throws IOException {
            if (start > 0 && start == end) { start = end = 0; }
            if (end == buf.length) {
                if (start > 0) {
                    System.arraycopy(buf, start, buf, 0, end - start);
                    end -= start;
                    start = 0;
                } else {
                    byte[] nb = new byte[buf.length * 2];
                    System.arraycopy(buf, 0, nb, 0, end);
                    buf = nb;
                }
            }
            int n = in.read(buf, end, buf.length - end);
            FileDescriptor[] got = sock.getAncillaryFileDescriptors();
            if (got != null) {
                for (FileDescriptor fd : got) fdq.add(fd);
                if (fdq.size() > MAX_QUEUED_FDS) throw new IOException("too many fds queued");
            }
            if (n < 0) throw new IOException("browser closed the socket");
            end += n;
        }

        private int intAt(int off) {
            return ((buf[off] & 0xff) << 24) | ((buf[off + 1] & 0xff) << 16) | ((buf[off + 2] & 0xff) << 8) | (buf[off + 3] & 0xff);
        }

        Msg next() throws IOException {
            while (end - start < HEADER) fill();
            int type = intAt(start), nfd = intAt(start + 4), len = intAt(start + 8);
            if (len < 0 || len > MAX_PAYLOAD || nfd < 0 || nfd > MAX_FDS) throw new IOException("bad header");
            while (end - start < HEADER + len) fill();
            byte[] p = new byte[len];
            System.arraycopy(buf, start + HEADER, p, 0, len);
            start += HEADER + len;
            if (nfd > fdq.size()) throw new IOException("message without its fds");
            FileDescriptor[] fds = new FileDescriptor[nfd];
            for (int i = 0; i < nfd; i++) fds[i] = fdq.poll();
            if (buf.length > 4 * (1 << 16) && end - start < (1 << 16)) {
                byte[] nb = new byte[1 << 16];
                System.arraycopy(buf, start, nb, 0, end - start);
                end -= start;
                start = 0;
                buf = nb;
            }
            return new Msg(type, p, fds);
        }

        void closeQueued() {
            FileDescriptor fd;
            while ((fd = fdq.poll()) != null) closeQuietly(fd);
        }
    }

    static void closeQuietly(FileDescriptor fd) {
        if (fd == null) return;
        try { Os.close(fd); } catch (Exception ignored) { }
    }

    static byte[] header(int type, int nfds, int len) {
        return ByteBuffer.allocate(HEADER).order(ByteOrder.BIG_ENDIAN).putInt(type).putInt(nfds).putInt(len).array();
    }
}
