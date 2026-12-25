package org.ombrine.browser;

import android.graphics.PixelFormat;
import android.media.Image;
import android.media.ImageWriter;
import android.os.SystemClock;
import android.util.Log;
import android.view.Surface;

import java.io.FileDescriptor;
import java.io.FileInputStream;
import java.nio.ByteBuffer;
import java.nio.channels.FileChannel;

/**
 * Puts the browser's frames on screen. The browser writes RGBA pixels into
 * shared memory (a memfd it sends with BUFFERS); for each FRAME this class
 * copies the named buffer into an ImageWriter image of the SurfaceView's
 * Surface and queues it: one memcpy, then SurfaceFlinger composes it
 * (RGBA_8888 has Go's premultiplied RGBA byte order, so transparent holes
 * show hardware video SurfaceViews behind GoView). Called on the socket
 * thread; the surface comes and goes on the UI thread, hence the lock.
 */
final class Presenter {
    private final Shell shell;

    // the surface (UI thread sets it)
    private Surface surface;
    private int sw, sh;
    private ImageWriter writer;

    // the browser's shared buffers
    private ByteBuffer map;
    private int w, h, stride, gen = -1, nbuf;

    // input-to-frame latency: uptime of each input event by seq
    private final long[] seqTime = new long[1 << 12];
    private int lastSeq;
    private int frames;
    private long copyNs, waitNs, latSum, latMax, latN, statStart;

    private long startUptime; // when the browser was started, for the first-frame log

    Presenter(Shell shell) { this.shell = shell; }

    synchronized void started(long uptimeMs) { startUptime = uptimeMs; }

    synchronized void setSurface(Surface s, int width, int height) {
        closeWriter();
        surface = s;
        sw = width;
        sh = height;
    }

    synchronized void clearSurface(Surface s) {
        // Only clear if s is still the active surface: an older Activity
        // finishing late (relaunch, update) must not wipe the live one.
        if (s != null && surface != s) return;
        closeWriter();
        surface = null;
    }

    private void closeWriter() {
        if (writer != null) {
            try { writer.close(); } catch (Exception ignored) { }
            writer = null;
        }
    }

    private static final long MAX_PIXELS = 64L << 20;
    private static final int MAX_SIZE = 512 << 20;

    /** Maps a new set of shared buffers (BUFFERS); the fd is closed here. */
    synchronized void map(int w, int h, int stride, int gen, int nbuf, int size, FileDescriptor fd) {
        boolean owned = false;
        try {
            if (fd == null) throw new IllegalArgumentException("BUFFERS without fd");
            if (!android.system.OsConstants.S_ISREG(android.system.Os.fstat(fd).st_mode)) {
                throw new IllegalArgumentException("BUFFERS fd is not a regular file");
            }
            if (w <= 0 || h <= 0 || w > 16384 || h > 16384 || (long) w * h > MAX_PIXELS
                    || stride < w * 4 || nbuf < 1 || nbuf > 4
                    || size <= 0 || size > MAX_SIZE || (long) nbuf * h * stride != size) {
                throw new IllegalArgumentException("bad BUFFERS " + w + "x" + h + " stride " + stride + " n " + nbuf + " size " + size);
            }
            owned = true;
            try (FileInputStream in = new FileInputStream(fd)) {
                FileChannel ch = in.getChannel();
                if (ch.size() < size) throw new IllegalArgumentException("memfd smaller than announced");
                map = ch.map(FileChannel.MapMode.READ_ONLY, 0, size);
            }
            this.w = w;
            this.h = h;
            this.stride = stride;
            this.gen = gen;
            this.nbuf = nbuf;
        } catch (Exception e) {
            Log.w(Shell.TAG, "map", e);
            if (!owned) Wire.closeQuietly(fd);
        }
    }

    /** Forgets the buffers (the connection ended). */
    synchronized void reset() {
        map = null;
        gen = -1;
    }

    void recordInput(int seq, long eventUptimeMs) {
        seqTime[seq & (seqTime.length - 1)] = eventUptimeMs;
    }

    /** Shows buffer buf of generation g, if it matches the surface. */
    synchronized void draw(int g, int buf, int seq) {
        if (g != gen || map == null || buf < 0 || buf >= nbuf || surface == null || !surface.isValid()) {
            return;
        }
        if (w != sw || h != sh) {
            // Buffer dimensions do not match the live surface (e.g. a
            // size change raced connect): re-send CONFIG so Go resizes
            // instead of dropping frames indefinitely.
            shell.requestResync();
            return;
        }
        long t0 = System.nanoTime();
        try {
            if (writer == null) writer = ImageWriter.newInstance(surface, 3, PixelFormat.RGBA_8888);
            Image img = writer.dequeueInputImage(); // may wait for a free buffer
            if (img.getWidth() != w || img.getHeight() != h) {
                // the writer still hands out buffers of the surface's old size
                // (keyboard, rotation): start a new one at the current size
                img.close();
                closeWriter();
                writer = ImageWriter.newInstance(surface, 3, PixelFormat.RGBA_8888);
                img = writer.dequeueInputImage();
            }
            long t1 = System.nanoTime();
            waitNs += t1 - t0;
            t0 = t1;
            Image.Plane pl = img.getPlanes()[0];
            ByteBuffer dst = pl.getBuffer();
            int rs = pl.getRowStride();
            ByteBuffer src = map.duplicate();
            int base = buf * h * stride;
            // copy what fits: a buffer of another size (should the new writer
            // still lag) gets the frame clipped rather than an overflow
            int ih = Math.min(img.getHeight(), h);
            int row = Math.min(Math.min(rs, img.getWidth() * 4), w * 4);
            if (rs == stride && row == w * 4 && img.getHeight() >= h && dst.capacity() >= h * stride) {
                src.position(base).limit(base + h * stride);
                dst.put(src);
            } else {
                for (int y = 0; y < ih && (long) y * rs + row <= dst.capacity(); y++) {
                    src.limit(base + y * stride + row).position(base + y * stride);
                    dst.position(y * rs);
                    dst.put(src);
                }
            }
            writer.queueInputImage(img);
        } catch (Exception e) {
            // the surface went away or wasn't ready yet: drop and ask for a
            // repaint if the surface is still valid so a transient failure
            // cannot leave a static page black
            Log.i(Shell.TAG, "draw: " + e);
            closeWriter();
            if (surface != null && surface.isValid()) shell.requestResync();
            return;
        }
        stats(t0, seq);
    }

    private void stats(long t0, int seq) {
        if (startUptime != 0) {
            Log.i(Shell.TAG, "first frame " + (SystemClock.uptimeMillis() - startUptime) + " ms after starting the browser");
            startUptime = 0;
        }
        long now = System.nanoTime();
        copyNs += now - t0;
        frames++;
        if (seq != 0 && seq != lastSeq) {
            lastSeq = seq;
            long lat = SystemClock.uptimeMillis() - seqTime[seq & (seqTime.length - 1)];
            if (lat >= 0 && lat < 10_000) {
                latSum += lat;
                latN++;
                latMax = Math.max(latMax, lat);
            }
        }
        if (statStart == 0) statStart = now;
        if (now - statStart > 5_000_000_000L) {
            double sec = (now - statStart) / 1e9;
            Log.i(Shell.TAG, String.format(java.util.Locale.ROOT,
                    "frames: %.1f fps, copy %.2f ms, buffer wait %.2f ms, input->frame avg %.1f ms max %d ms (n=%d)",
                    frames / sec, copyNs / 1e6 / frames, waitNs / 1e6 / frames, latN == 0 ? 0.0 : (double) latSum / latN, latMax, latN));
            frames = 0;
            copyNs = waitNs = latSum = latMax = latN = 0;
            statStart = now;
        }
    }
}
