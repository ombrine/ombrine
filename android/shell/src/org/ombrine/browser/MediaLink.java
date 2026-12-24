package org.ombrine.browser;

import java.io.FileDescriptor;
import java.io.PrintWriter;
import java.util.HashMap;
import java.util.Map;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.TimeUnit;

import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.ServiceConnection;
import android.os.DeadObjectException;
import android.os.IBinder;
import android.os.Parcel;
import android.os.ParcelFileDescriptor;
import android.os.SharedMemory;
import android.os.SystemClock;
import android.util.Log;
import android.view.Surface;

/**
 * The shell's side of the media service (REQUEST MEDIA_HELPER and
 * MEDIA_STOP, android/PROTOCOL.md): binds MediaService, creates the
 * socket pair and the shared memory region, hands one end and the region
 * to the service over Binder and replies to the browser with the other
 * end and the region's fd. Everything runs on its own worker thread, never
 * on the shell socket's reader thread, and every request gets exactly one
 * reply.
 */
final class MediaLink {
    private static final String TAG = "ombrine-media";
    // the browser asks for 3 channels of 16 MiB (platform/mediahelper)
    private static final int MIN_SHM = 1 << 20, MAX_SHM = 64 << 20;
    private static final long BIND_WAIT_MS = 5000;
    /** Bounds a whole start, every bind attempt included (the browser waits 15 s). */
    private static final long START_DEADLINE_MS = 10000;

    private static MediaLink inst;

    static synchronized MediaLink get(Shell sh) {
        if (inst == null) inst = new MediaLink(sh);
        return inst;
    }

    private final Shell sh;
    private final Context app;
    private final ExecutorService ex = Executors.newSingleThreadExecutor();
    /**
     * Surface transactions (TX_SURFACE) run on their own thread: a :media
     * whose decoder is wedged inside MediaCodec can block them, and that
     * must never hold up ex, which runs REQ_MEDIA_STOP (the browser's way
     * to kill a hung service) and service starts.
     */
    private final ExecutorService surfEx = Executors.newSingleThreadExecutor();

    // written on the worker thread only; volatile: surfEx reads it
    private volatile Conn conn;
    private int pid; // the service process serving the browser, 0: none

    // Active video Surfaces (layerID -> Surface), guarded by surfLock.
    // Replayed whenever MediaService (re)starts.
    private final Object surfLock = new Object();
    private final Map<Integer, Surface> surfaces = new HashMap<>();

    private MediaLink(Shell sh) {
        this.sh = sh;
        this.app = sh.app;
    }

    /** One binding. */
    private final class Conn implements ServiceConnection {
        final CountDownLatch up = new CountDownLatch(1);
        volatile IBinder binder;
        volatile boolean dead;

        @Override public void onServiceConnected(ComponentName n, IBinder b) {
            binder = b;
            up.countDown();
        }

        @Override public void onServiceDisconnected(ComponentName n) {
            // the service process died: drop the binding so that Android
            // does not restart it with nobody to serve
            dead = true;
            final Conn c = this;
            ex.execute(new Runnable() { public void run() {
                if (conn == c) {
                    pid = 0; // already gone: never signal a pid that may be reused
                    unbind();
                }
            }});
        }

        @Override public void onBindingDied(ComponentName n) { onServiceDisconnected(n); }

        @Override public void onNullBinding(ComponentName n) {
            dead = true;
            up.countDown();
        }
    }

    void request(final int req, final int kind, final String[] items) {
        ex.execute(new Runnable() { public void run() {
            if (kind == Wire.REQ_MEDIA_STOP) {
                unbind();
                sh.reply(req, Wire.OK, new String[0]);
            } else {
                start(req, items);
            }
        }});
    }

    /**
     * Drops the binding and ends the service process: a hung service
     * would ignore the unbind, and the browser's supervision relies on a
     * stopped service being gone. The process has the shell's uid, so the
     * shell may kill it.
     */
    private void unbind() {
        if (pid > 0 && pid != android.os.Process.myPid() && isMediaProcess(pid)) android.os.Process.killProcess(pid);
        pid = 0;
        Conn c = conn;
        conn = null;
        if (c != null) {
            try {
                app.unbindService(c);
            } catch (IllegalArgumentException ignored) {
                // not bound any more
            }
        }
    }

    /** Whether pid is still our ":media" process (its command line names it). */
    private static boolean isMediaProcess(int pid) {
        byte[] b = new byte[128];
        int n;
        try (java.io.FileInputStream in = new java.io.FileInputStream("/proc/" + pid + "/cmdline")) {
            n = in.read(b);
        } catch (java.io.IOException e) {
            return false;
        }
        if (n <= 0) return false;
        int end = 0;
        while (end < n && b[end] != 0) end++;
        String name = new String(b, 0, end, java.nio.charset.StandardCharsets.UTF_8);
        return name.endsWith(":media");
    }

    /** Binds a fresh service; null on failure (with the reason logged). */
    private IBinder bind(long waitMs) throws InterruptedException {
        unbind();
        Conn c = new Conn();
        Intent i = new Intent(app, MediaService.class);
        boolean ok;
        try {
            ok = app.bindService(i, c, Context.BIND_AUTO_CREATE);
        } catch (SecurityException e) {
            Log.w(TAG, "bind", e);
            ok = false;
        }
        if (!ok) {
            try { app.unbindService(c); } catch (IllegalArgumentException ignored) { }
            return null;
        }
        conn = c;
        if (!c.up.await(waitMs, TimeUnit.MILLISECONDS) || c.binder == null) {
            unbind();
            return null;
        }
        return c.binder;
    }

    private void start(int req, String[] items) {
        int size;
        try {
            size = items.length >= 1 ? Integer.parseInt(items[0]) : 0;
        } catch (NumberFormatException e) {
            size = 0;
        }
        if (size < MIN_SHM || size > MAX_SHM || items.length > 2) {
            sh.replyError(req, Wire.ERROR, "bad media request");
            return;
        }
        if (items.length == 2 && !items[1].isEmpty() && !"test".equals(items[1])) {
            sh.replyError(req, Wire.ERROR, "bad media request");
            return;
        }
        // test ops (crash/hang injection over the socket): debuggable builds only
        boolean test = items.length == 2 && "test".equals(items[1])
                && (app.getApplicationInfo().flags & android.content.pm.ApplicationInfo.FLAG_DEBUGGABLE) != 0;
        SharedMemory sm = null;
        ParcelFileDescriptor[] sp = null;
        ParcelFileDescriptor shmFd = null;
        try {
            sm = SharedMemory.create("ombrine-media", size);
            sp = ParcelFileDescriptor.createSocketPair();
            String err = "media service did not start";
            boolean started = false;
            long deadline = SystemClock.elapsedRealtime() + START_DEADLINE_MS;
            for (int attempt = 0; attempt < 4 && !started; attempt++) {
                if (attempt > 0) Thread.sleep(150L * attempt);
                long left = deadline - SystemClock.elapsedRealtime();
                if (left < 500) break;
                IBinder b = bind(Math.min(BIND_WAIT_MS, left));
                if (b == null) {
                    err = "media service not available";
                    continue;
                }
                Parcel data = Parcel.obtain(), reply = Parcel.obtain();
                try {
                    data.writeInt(test ? 1 : 0);
                    sm.writeToParcel(data, 0);
                    data.writeFileDescriptor(sp[1].getFileDescriptor());
                    b.transact(MediaService.TX_START, data, reply, 0);
                    int st = reply.readInt();
                    String msg = reply.readString();
                    int spid = reply.readInt();
                    if (st == MediaService.START_OK) {
                        started = true;
                        pid = spid;
                        replaySurfaces(b); // queued on surfEx, after any pending surface change
                    } else {
                        err = msg == null ? "media service error" : msg;
                        if (st != MediaService.START_BUSY) break;
                        // an instance still serving an earlier browser (it has
                        // not seen EOF yet): kill it (unbind checks that the
                        // pid is our :media process) and bind a fresh one
                        pid = spid;
                        unbind();
                    }
                } catch (DeadObjectException e) {
                    err = "media service died";
                    unbind();
                } finally {
                    data.recycle();
                    reply.recycle();
                }
            }
            if (!started) {
                unbind();
                sh.replyError(req, Wire.NOT_FOUND, err);
                return;
            }
            shmFd = fdOf(sm);
            sh.reply(req, Wire.OK, new String[0], sp[0].getFileDescriptor(), shmFd.getFileDescriptor());
        } catch (Exception e) {
            Log.w(TAG, "start", e);
            unbind();
            sh.replyError(req, Wire.ERROR, String.valueOf(e));
        } finally {
            if (sp != null) for (ParcelFileDescriptor p : sp) closeQuietly(p);
            closeQuietly(shmFd);
            if (sm != null) sm.close();
        }
    }

    /**
     * A duplicate of the region's fd. SharedMemory has no public fd
     * getter, but its parcel form is exactly the fd
     * (SharedMemory.writeToParcel writes one file descriptor).
     */
    private static ParcelFileDescriptor fdOf(SharedMemory sm) {
        Parcel p = Parcel.obtain();
        try {
            sm.writeToParcel(p, 0);
            p.setDataPosition(0);
            ParcelFileDescriptor pfd = p.readFileDescriptor();
            if (pfd == null) throw new IllegalStateException("no shared memory fd");
            return pfd;
        } finally {
            p.recycle();
        }
    }

    /**
     * Fault injection for `adb shell dumpsys activity
     * org.ombrine.browser/.MainActivity ombrine-media-crash|-hang|-panic`
     * (debuggable builds, DUMP permission holders only): tests the
     * browser's supervision.
     */
    void debug(final String what, PrintWriter w) {
        final int kind = "ombrine-media-crash".equals(what) ? MediaProto.TEST_CRASH
                : "ombrine-media-hang".equals(what) ? MediaProto.TEST_HANG
                : "ombrine-media-panic".equals(what) ? MediaProto.TEST_PANIC : 0;
        if (kind == 0) {
            w.println("ombrine: media dump args: ombrine-media-crash | ombrine-media-hang | ombrine-media-panic");
            return;
        }
        if ((app.getApplicationInfo().flags & android.content.pm.ApplicationInfo.FLAG_DEBUGGABLE) == 0) {
            w.println("ombrine: media " + what + ": not available (debuggable builds only)");
            return;
        }
        final String[] res = {"no media service"};
        final CountDownLatch done = new CountDownLatch(1);
        ex.execute(new Runnable() { public void run() {
            try {
                Conn c = conn;
                IBinder b = c == null ? null : c.binder;
                if (b == null) return;
                Parcel data = Parcel.obtain(), reply = Parcel.obtain();
                try {
                    data.writeInt(kind);
                    b.transact(MediaService.TX_TEST, data, reply, 0);
                    res[0] = reply.readInt() == 0 ? "injected" : "the service is not serving";
                } catch (Exception e) {
                    res[0] = "failed: " + e;
                } finally {
                    data.recycle();
                    reply.recycle();
                }
            } finally {
                done.countDown();
            }
        }});
        try {
            done.await(3, TimeUnit.SECONDS);
        } catch (InterruptedException ignored) { }
        w.println("ombrine: media " + what + ": " + res[0]);
    }

    /**
     * Registers or removes a hardware video layer's Surface and forwards it
     * to MediaService over Binder. When sync is true (surfaceDestroyed), waits
     * briefly so MediaCodec detaches before the Surface is torn down.
     */
    void setSurface(final int layerID, final Surface surface, boolean sync) {
        if (layerID == 0) return;
        synchronized (surfLock) {
            if (surface != null && surface.isValid()) {
                surfaces.put(layerID, surface);
            } else {
                surfaces.remove(layerID);
            }
        }
        final CountDownLatch done = sync ? new CountDownLatch(1) : null;
        surfEx.execute(new Runnable() { public void run() {
            try {
                Conn c = conn;
                IBinder b = c == null ? null : c.binder;
                if (b != null) sendSurfaceBinder(b, layerID, surface);
            } finally {
                if (done != null) done.countDown();
            }
        }});
        if (done != null) {
            try { done.await(250, TimeUnit.MILLISECONDS); } catch (InterruptedException ignored) { }
        }
    }

    /** Detaches all tracked Surfaces (browser exited or disconnected). */
    void clearSurfaces() {
        final Integer[] ids;
        synchronized (surfLock) {
            ids = surfaces.keySet().toArray(new Integer[0]);
            surfaces.clear();
        }
        if (ids.length == 0) return;
        surfEx.execute(new Runnable() { public void run() {
            Conn c = conn;
            IBinder b = c == null ? null : c.binder;
            if (b == null) return;
            for (int id : ids) sendSurfaceBinder(b, id, null);
        }});
    }

    private void replaySurfaces(final IBinder b) {
        // on surfEx so that it is ordered with setSurface/clearSurfaces:
        // the snapshot is taken when it runs, never resurrecting a Surface
        // whose removal is already queued
        surfEx.execute(new Runnable() { public void run() {
            Map<Integer, Surface> snap;
            synchronized (surfLock) {
                if (surfaces.isEmpty()) return;
                snap = new HashMap<>(surfaces);
            }
            for (Map.Entry<Integer, Surface> e : snap.entrySet()) {
                Surface s = e.getValue();
                if (s != null && s.isValid()) sendSurfaceBinder(b, e.getKey(), s);
            }
        }});
    }

    private static void sendSurfaceBinder(IBinder b, int layerID, Surface s) {
        Parcel data = Parcel.obtain(), reply = Parcel.obtain();
        try {
            data.writeInt(layerID);
            if (s != null && s.isValid()) {
                data.writeInt(1);
                s.writeToParcel(data, 0);
            } else {
                data.writeInt(0);
            }
            b.transact(MediaService.TX_SURFACE, data, reply, 0);
        } catch (Exception e) {
            Log.w(TAG, "surface tx layer " + layerID, e);
        } finally {
            data.recycle();
            reply.recycle();
        }
    }

    void dumpStats(PrintWriter w) {
        final String[] res = {"no media service"};
        final CountDownLatch done = new CountDownLatch(1);
        ex.execute(new Runnable() { public void run() {
            try {
                Conn c = conn;
                IBinder b = c == null ? null : c.binder;
                if (b == null) return;
                Parcel data = Parcel.obtain(), reply = Parcel.obtain();
                try {
                    b.transact(MediaService.TX_STATS, data, reply, 0);
                    String s = reply.readString();
                    if (s != null) res[0] = s;
                } catch (Exception e) {
                    res[0] = "failed: " + e;
                } finally {
                    data.recycle();
                    reply.recycle();
                }
            } finally {
                done.countDown();
            }
        }});
        try { done.await(2, TimeUnit.SECONDS); } catch (InterruptedException ignored) { }
        w.println("media service: " + res[0]);
    }

    private static void closeQuietly(ParcelFileDescriptor p) {
        if (p != null) try { p.close(); } catch (Exception ignored) { }
    }
}
