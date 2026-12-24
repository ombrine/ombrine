package org.ombrine.browser;

import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.nio.ByteBuffer;

import android.app.Application;
import android.app.Service;
import android.content.Intent;
import android.os.Binder;
import android.os.IBinder;
import android.os.Parcel;
import android.os.ParcelFileDescriptor;
import android.os.Process;
import android.os.SharedMemory;
import android.util.Log;
import android.view.Surface;

/**
 * The media helper on Android: a bound service in its own process
 * (":media"; not an isolated process, where MediaCodec cannot run: see
 * AndroidManifest.xml)
 * that runs MediaCodec for the Go browser. The shell (MediaLink) binds
 * it, hands over one end of a stream socket and a shared memory region
 * with {@link #TX_START}, and passes the other end and the region to the
 * browser, which then speaks the media helper protocol
 * (media/codec/video/hw/remote) directly with this process. The browser
 * keeps every bitstream check and only sends validated access units.
 *
 * The process serves exactly one browser connection and exits when the
 * socket closes (the browser stopped it, crashed or was killed).
 */
public final class MediaService extends Service {
    private static final String TAG = "ombrine-media";

    /** data: flags i32 (1: obey test ops), SharedMemory, socket fd; reply: status i32, message, pid i32. */
    static final int TX_START = IBinder.FIRST_CALL_TRANSACTION;
    /** data: kind i32 (MediaProto.TEST_*); reply: status i32. Fault injection for dumpsys (DUMP holders only). */
    static final int TX_TEST = IBinder.FIRST_CALL_TRANSACTION + 1;
    /** data: layerID i32, hasSurface i32 (0|1), [Surface]; reply: status i32. */
    static final int TX_SURFACE = IBinder.FIRST_CALL_TRANSACTION + 2;
    /** data: none; reply: stats string. */
    static final int TX_STATS = IBinder.FIRST_CALL_TRANSACTION + 3;

    static final int START_OK = 0, START_BUSY = 1, START_ERROR = 2;

    private final Object lock = new Object();
    private boolean started;
    private MediaServer server;
    private final MediaCodecs.SurfaceRegistry surfaces = new MediaCodecs.SurfaceRegistry();

    private final Binder binder = new Binder() {
        @Override protected boolean onTransact(int code, Parcel data, Parcel reply, int flags) {
            if (code != TX_START && code != TX_TEST && code != TX_SURFACE && code != TX_STATS) return false;
            // exported=false already limits callers to this app; check anyway
            if (Binder.getCallingUid() != getApplicationInfo().uid && Binder.getCallingUid() != Process.myUid()) {
                return false;
            }
            try {
                if (code == TX_START) start(data, reply);
                else if (code == TX_TEST) test(data.readInt(), reply);
                else if (code == TX_SURFACE) surface(data, reply);
                else stats(reply);
            } catch (RuntimeException e) {
                Log.w(TAG, "transaction", e);
                if (reply != null) {
                    reply.setDataPosition(0);
                    reply.writeInt(START_ERROR);
                    reply.writeString(String.valueOf(e));
                    reply.writeInt(Process.myPid());
                }
            }
            return true;
        }
    };

    @Override public IBinder onBind(Intent intent) { return binder; }

    private void start(Parcel data, Parcel reply) {
        int flags = data.readInt();
        SharedMemory sm = SharedMemory.CREATOR.createFromParcel(data);
        ParcelFileDescriptor sock = data.readFileDescriptor();
        synchronized (lock) {
            if (started) {
                sm.close();
                closeQuietly(sock);
                reply.writeInt(START_BUSY);
                reply.writeString("media service already serving");
                reply.writeInt(Process.myPid());
                return;
            }
            started = true;
        }
        if (sock == null) {
            sm.close();
            throw new IllegalArgumentException("no socket");
        }
        final ByteBuffer shm;
        try {
            shm = sm.mapReadWrite();
        } catch (Exception e) {
            closeQuietly(sock);
            throw new IllegalStateException("map: " + e);
        } finally {
            sm.close(); // the mapping stays valid
        }
        final ParcelFileDescriptor s = sock;
        final boolean debuggable = (getApplicationInfo().flags & android.content.pm.ApplicationInfo.FLAG_DEBUGGABLE) != 0;
        final boolean test = (flags & 1) != 0 && debuggable;
        server = new MediaServer(new FileInputStream(s.getFileDescriptor()), new FileOutputStream(s.getFileDescriptor()),
                shm, test, new MediaCodecs(surfaces), new Runnable() { public void run() { die("crash requested"); } });
        Thread t = new Thread(new Runnable() { public void run() {
            try {
                server.serve();
            } catch (Throwable e) {
                Log.w(TAG, "serve", e);
            }
            closeQuietly(s);
            die("browser connection closed");
        }}, "media-serve");
        t.start();
        reply.writeInt(START_OK);
        reply.writeString("");
        reply.writeInt(Process.myPid());
        Log.i(TAG, "serving the browser (process " + processName() + ", uid " + Process.myUid() + ")");
    }

    private void test(int kind, Parcel reply) {
        if ((getApplicationInfo().flags & android.content.pm.ApplicationInfo.FLAG_DEBUGGABLE) == 0) {
            if (reply != null) reply.writeInt(1); // fault injection: debuggable builds only
            return;
        }
        MediaServer s = server;
        if (reply != null) reply.writeInt(s != null ? 0 : 1);
        if (s == null) return;
        switch (kind) {
            case MediaProto.TEST_CRASH:
                die("crash injected");
                break;
            case MediaProto.TEST_HANG:
                s.hang();
                break;
            case MediaProto.TEST_PANIC:
                new Thread(new Runnable() { public void run() {
                    throw new IllegalStateException("media service: injected panic");
                }}).start();
                break;
        }
    }

    private void surface(Parcel data, Parcel reply) {
        int layerID = data.readInt();
        int has = data.readInt();
        Surface s = has != 0 ? Surface.CREATOR.createFromParcel(data) : null;
        surfaces.set(layerID, s);
        if (reply != null) reply.writeInt(0);
    }

    private void stats(Parcel reply) {
        if (reply != null) reply.writeString(surfaces.stats());
    }

    /** Ends the process: one process serves one browser connection. */
    private void die(String why) {
        Log.i(TAG, "exiting: " + why);
        surfaces.closeAll();
        if (!separateProcess()) {
            // the fallback without a separate process: stop serving only
            synchronized (lock) {
                started = false;
                server = null;
            }
            stopSelf();
            return;
        }
        Process.killProcess(Process.myPid());
        System.exit(0);
    }

    private static String processName() {
        String n = Application.getProcessName();
        return n == null ? "" : n;
    }

    private static boolean separateProcess() { return processName().contains(":media"); }

    private static void closeQuietly(ParcelFileDescriptor p) {
        if (p != null) try { p.close(); } catch (Exception ignored) { }
    }
}
