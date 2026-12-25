package org.ombrine.browser;

import android.app.ActivityManager;
import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.content.ActivityNotFoundException;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.ContentResolver;
import android.content.ContentValues;
import android.content.Context;
import android.content.Intent;
import android.database.Cursor;
import android.net.ConnectivityManager;
import android.net.LinkProperties;
import android.net.LocalSocket;
import android.net.LocalSocketAddress;
import android.net.Network;
import android.net.NetworkCapabilities;
import android.net.Uri;
import android.os.Handler;
import android.os.Looper;
import android.os.ParcelFileDescriptor;
import android.os.SystemClock;
import android.provider.MediaStore;
import android.provider.OpenableColumns;
import android.system.Os;
import android.security.keystore.KeyGenParameterSpec;
import android.security.keystore.KeyProperties;
import android.util.Log;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileDescriptor;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.io.PrintWriter;
import java.net.InetAddress;
import java.nio.charset.StandardCharsets;
import java.security.KeyStore;
import java.security.SecureRandom;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;
import java.util.Locale;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

import javax.crypto.Cipher;
import javax.crypto.KeyGenerator;
import javax.crypto.SecretKey;
import javax.crypto.spec.GCMParameterSpec;

/**
 * The process-wide half of the shell: it starts and supervises the Go
 * browser (libombrine.so from nativeLibraryDir), owns the socket to it,
 * and serves its requests (clipboard, Keystore, notifications, sharing,
 * files). It outlives Activity re-creation; MainActivity attaches to it
 * for everything that needs a window.
 */
final class Shell {
    static final String TAG = "ombrine";
    private static Shell instance;

    static synchronized Shell get(Context c) {
        if (instance == null) instance = new Shell(c.getApplicationContext());
        return instance;
    }

    final Context app;
    final Handler main = new Handler(Looper.getMainLooper());
    final Presenter presenter = new Presenter(this);
    final VideoLayers videoLayers = new VideoLayers(this);
    private final ExecutorService bg = Executors.newSingleThreadExecutor();
    final Audio audio;
    final Capture capture;

    volatile MainActivity act;

    // child process and connection
    private Process child;
    private volatile LocalSocket sock;
    private OutputStream out;
    private final Object outLock = new Object();
    private boolean stopping;
    // start() came while a stopping browser was still saving and quitting:
    // start a new one as soon as it exits (two must never share the profile)
    private boolean startAfterExit;
    private String startAfterExitURL;
    // browsers left by an earlier shell process are looked for once per
    // shell (strays): while they are being stopped, start() only records
    // the link to open
    private boolean straysChecked, waitingStrays;
    private String strayURL;
    private final long[] crashTimes = new long[3];
    private int crashIdx;
    private final StringBuilder errTail = new StringBuilder();
    private String startURL;

    // state replayed when (re)connected
    private byte[] lastConfig;
    private int lifecycle = -1;
    private final List<byte[]> queued = new ArrayList<>(); // INTENT messages before the connection
    volatile boolean secure; // FLAG_SECURE while a private tab is in front

    private int seq;
    private final String notifyToken;

    private Shell(Context app) {
        this.app = app;
        byte[] nt = new byte[16];
        new SecureRandom().nextBytes(nt);
        StringBuilder nhex = new StringBuilder(32);
        for (byte b : nt) nhex.append(String.format(Locale.ROOT, "%02x", b & 0xff));
        notifyToken = nhex.toString();
        audio = new Audio(this, app);
        capture = new Capture(this, app);
        watchNetwork();
        // shares to other apps left by an earlier process: revoke and delete
        // the expired ones (Shares; security re-audit AND-1)
        bg.execute(new Runnable() { public void run() { expireShares(Shares.MAX_SHARES); } });
    }

    // ---- child process -------------------------------------------------

    synchronized boolean running() { return child != null; }

    /** Starts the browser unless it runs. url: an http(s) link to open. */
    synchronized void start(String url) {
        if (child != null) {
            if (stopping) {
                startAfterExit = true;
                startAfterExitURL = url;
            }
            return;
        }
        if (waitingStrays) {
            if (url != null) strayURL = url;
            return;
        }
        if (!straysChecked) {
            straysChecked = true;
            final List<Integer> strays = strayBrowsers();
            if (!strays.isEmpty()) {
                waitingStrays = true;
                strayURL = url;
                thread("go-strays", new Runnable() { public void run() {
                    stopStrays(strays);
                    final String u;
                    synchronized (Shell.this) { waitingStrays = false; u = strayURL; strayURL = null; }
                    main.post(new Runnable() { public void run() { start(u); } });
                }});
                return;
            }
        }
        stopping = false;
        startURL = url;
        try {
            spawn();
        } catch (Exception e) {
            Log.e(TAG, "cannot start the browser", e);
            showFatal(Str.get(app, "start_failed", "Ombrine could not start: %1$s", String.valueOf(e)));
        }
    }

    private void spawn() throws Exception {
        String exe = app.getApplicationInfo().nativeLibraryDir + "/libombrine.so";
        File cache = app.getCacheDir();
        File tmp = new File(cache, "tmp");
        tmp.mkdirs();
        File prof = new File(app.getFilesDir(), "ombrine/profile"); // = internal/appdirs default
        prof.mkdirs();
        byte[] tok = new byte[16];
        new SecureRandom().nextBytes(tok);
        StringBuilder hex = new StringBuilder();
        for (byte b : tok) hex.append(String.format(Locale.ROOT, "%02x", b & 0xff));
        final String token = hex.toString();
        final String sockPath = new File(cache, "sock-" + hex.substring(0, 8)).getPath();

        List<String> argv = new ArrayList<>(Arrays.asList(exe, "-profile", prof.getPath()));
        String safeStart = Intents.validWebURL(startURL);
        if (safeStart != null) {
            argv.add("--");
            argv.add(safeStart);
        }
        ProcessBuilder pb = new ProcessBuilder(argv);
        java.util.Map<String, String> env = pb.environment();
        env.put("OMBRINE_ANDROID_SOCK", sockPath);
        env.put("OMBRINE_ANDROID_SDK", Integer.toString(android.os.Build.VERSION.SDK_INT));
        env.put("HOME", app.getFilesDir().getPath());
        env.put("OMBRINE_FILES_DIR", app.getFilesDir().getPath());
        env.put("OMBRINE_CACHE_DIR", cache.getPath());
        env.put("TMPDIR", tmp.getPath());
        // Go keeps MADV_FREE on GOOS=android (MADV_DONTNEED only for "linux"):
        // freed heap would stay in our RSS until the kernel reclaims it, and
        // Android's memory accounting would see it the whole time
        env.put("GODEBUG", "madvdontneed=1");
        env.put("TZ", java.util.TimeZone.getDefault().getID());
        env.put("OMBRINE_LOCALES", locales());
        String[] dns = networkInfo();
        env.put("OMBRINE_DNS", dns[0]);
        env.put("OMBRINE_PRIVATE_DNS", dns[1]);
        ActivityManager am = (ActivityManager) app.getSystemService(Context.ACTIVITY_SERVICE);
        ActivityManager.MemoryInfo mi = new ActivityManager.MemoryInfo();
        am.getMemoryInfo(mi);
        env.put("OMBRINE_MEMCLASS", Integer.toString(am.getMemoryClass()));
        env.put("OMBRINE_TOTAL_RAM", Long.toString(mi.totalMem >> 20));
        env.put("OMBRINE_LOW_RAM", am.isLowRamDevice() ? "1" : "0");
        // the updatable Conscrypt store alone when present: /system's may
        // still hold roots Google has removed since
        File apexCA = new File("/apex/com.android.conscrypt/cacerts");
        env.put("SSL_CERT_DIR", apexCA.isDirectory() ? apexCA.getPath() : "/system/etc/security/cacerts");
        pb.redirectErrorStream(true);
        final long t0 = SystemClock.uptimeMillis();
        final Process p = pb.start();
        child = p;
        presenter.started(t0);
        OutputStream stdin = p.getOutputStream();
        stdin.write((token + "\n").getBytes(StandardCharsets.US_ASCII));
        stdin.flush();
        stdin.close();
        Log.i(TAG, "started the browser (" + android.os.Build.SUPPORTED_ABIS[0] + ")");
        thread("go-log", new Runnable() { public void run() { pumpLog(p); } });
        thread("go-wait", new Runnable() { public void run() { waitChild(p); } });
        thread("go-sock", new Runnable() { public void run() { connect(p, sockPath, token, t0); } });
    }

    /**
     * Browser processes left by an earlier shell process: Android killed the
     * app (an ANR, the memory killer) while its browser was still saving and
     * holding the profile lock. /proc lists only our own uid's processes.
     */
    private static List<Integer> strayBrowsers() {
        List<Integer> out = new ArrayList<>();
        File[] ps = new File("/proc").listFiles();
        if (ps == null) return out;
        int me = android.os.Process.myPid();
        for (File f : ps) {
            String n = f.getName();
            if (n.isEmpty() || n.charAt(0) < '0' || n.charAt(0) > '9') continue;
            int pid;
            try { pid = Integer.parseInt(n); } catch (NumberFormatException e) { continue; }
            if (pid == me) continue;
            String exe = argv0(new File(f, "cmdline"));
            if (exe != null && exe.endsWith("/libombrine.so")) out.add(pid);
        }
        return out;
    }

    private static String argv0(File cmdline) {
        try (FileInputStream in = new FileInputStream(cmdline)) {
            byte[] b = new byte[512];
            int n = in.read(b);
            if (n <= 0) return null;
            int end = 0;
            while (end < n && b[end] != 0) end++;
            return new String(b, 0, end, StandardCharsets.UTF_8);
        } catch (Exception e) {
            return null;
        }
    }

    /**
     * Stops stray browsers the way stop() does: SIGTERM, which saves the
     * session and exits within 10 s (the profile lock goes with the
     * process), then SIGKILL.
     */
    private static void stopStrays(List<Integer> pids) {
        Log.i(TAG, "stopping " + pids.size() + " browser(s) left by an earlier start");
        for (int pid : pids) android.os.Process.sendSignal(pid, 15);
        if (waitGone(pids, 11_000)) return;
        for (int pid : pids) if (new File("/proc/" + pid).exists()) android.os.Process.killProcess(pid);
        waitGone(pids, 1_000);
    }

    private static boolean waitGone(List<Integer> pids, long ms) {
        long end = SystemClock.uptimeMillis() + ms;
        while (true) {
            boolean alive = false;
            for (int pid : pids) if (new File("/proc/" + pid).exists()) { alive = true; break; }
            if (!alive) return true;
            if (SystemClock.uptimeMillis() >= end) return false;
            SystemClock.sleep(100);
        }
    }

    private static void thread(String name, Runnable r) {
        Thread t = new Thread(r, name);
        t.setDaemon(true);
        t.start();
    }

    /** Copies the browser's stderr to logcat and keeps its tail for crash reports. */
    private void pumpLog(Process p) {
        try {
            BufferedReader r = new BufferedReader(new InputStreamReader(p.getInputStream(), StandardCharsets.UTF_8));
            for (String l; (l = r.readLine()) != null; ) {
                Log.i(TAG + "-go", l);
                if (l.startsWith(PROFILE_BUSY)) {
                    main.post(new Runnable() { public void run() { if (act != null) act.showProfileBusy(); } });
                }
                synchronized (errTail) {
                    errTail.append(l).append('\n');
                    if (errTail.length() > 64 << 10) errTail.delete(0, errTail.length() - (48 << 10));
                }
            }
        } catch (Exception ignored) { }
    }

    // cmd/browser's line when another browser still holds the profile lock
    // (it then runs a temporary private session)
    private static final String PROFILE_BUSY = "ombrine: the profile is in use by another browser instance";

    /** The profile-busy notice's Retry: quit the temporary session, stop what holds the profile, start again. */
    synchronized void retryProfile() {
        straysChecked = false; // look for the holder again once the temporary session exits
        Process p = child;
        if (p == null) { start(null); return; }
        startAfterExit = true;
        startAfterExitURL = null;
        stopping = true;
        closeSocket();
        p.destroy(); // a private session: nothing to save
    }

    private void waitChild(Process p) {
        int code;
        try { code = p.waitFor(); } catch (InterruptedException e) { return; }
        Log.i(TAG, "browser exited with " + code);
        boolean restart;
        synchronized (this) {
            if (child != p) return;
            child = null;
            closeSocket();
            if (startAfterExit) {
                startAfterExit = false;
                final String u = startAfterExitURL;
                main.post(new Runnable() { public void run() { start(u); } });
                return;
            }
            restart = !stopping && code != 0;
            if (!stopping && code == 0) {
                // the browser quit on purpose: close the app (the Activity of
                // that browser, not one started since)
                final MainActivity a = act;
                main.post(new Runnable() { public void run() { if (a != null && act == a) a.finishAndRemoveTask(); } });
                return;
            }
        }
        if (!restart) return;
        String tail;
        synchronized (errTail) { tail = errTail.toString(); errTail.setLength(0); }
        saveCrash(code, tail);
        long now = SystemClock.elapsedRealtime();
        long oldest = crashTimes[crashIdx];
        crashTimes[crashIdx] = now;
        crashIdx = (crashIdx + 1) % crashTimes.length;
        if (oldest != 0 && now - oldest < 60_000) {
            showFatal(Str.get(app, "crash_loop", "Ombrine keeps crashing (exit status %1$d).", code) + "\n\n" + lastLines(tail, 30));
            return;
        }
        main.post(new Runnable() { public void run() {
            if (act != null) act.toast(Str.get(app, "restarted", "Ombrine restarted after a crash"));
            synchronized (Shell.this) { startURL = null; }
            start(null);
        }});
    }

    private void saveCrash(int code, String tail) {
        try {
            File d = new File(app.getFilesDir(), "crash");
            d.mkdirs();
            FileOutputStream f = new FileOutputStream(new File(d, "last.txt"));
            f.write(("exit status " + code + " at " + new java.util.Date() + "\n\n" + tail).getBytes(StandardCharsets.UTF_8));
            f.close();
        } catch (Exception e) { Log.w(TAG, "crash report", e); }
    }

    private static String lastLines(String s, int n) {
        int i = s.length();
        while (n-- > 0 && i > 0) i = s.lastIndexOf('\n', i - 2) + 1;
        return s.substring(Math.max(0, i));
    }

    private void showFatal(final String text) {
        main.post(new Runnable() { public void run() { if (act != null) act.showFatal(text); } });
    }

    /** Stops the browser (the app is finishing): it saves its session on EOF. */
    synchronized void stop() {
        stopping = true;
        final Process p = child;
        closeSocket();
        if (p != null) {
            // EOF first (the browser saves and exits), then SIGTERM, which
            // gives it 10 more seconds, then SIGKILL
            main.postDelayed(new Runnable() { public void run() { p.destroy(); } }, 8000);
            main.postDelayed(new Runnable() { public void run() { if (p.isAlive()) p.destroyForcibly(); } }, 19000);
        }
    }

    /** Restarts after a fatal error (the error screen's button). */
    void restart() {
        synchronized (this) { Arrays.fill(crashTimes, 0); }
        start(null);
    }

    // ---- connection ----------------------------------------------------

    private void connect(Process p, String path, String token, long t0) {
        LocalSocket s = null;
        // Wait up to 20 s (matching Go's acceptTimeout and safely above
        // Android's 10 s profileLockWait on package update), aborting early
        // if the browser exits.
        for (int i = 0; i < 1000 && s == null; i++) {
            synchronized (this) { if (child != p) return; }
            if (!p.isAlive()) return;
            try {
                LocalSocket ls = new LocalSocket();
                ls.connect(new LocalSocketAddress(path, LocalSocketAddress.Namespace.FILESYSTEM));
                s = ls;
            } catch (Exception e) {
                SystemClock.sleep(20);
            }
        }
        if (s == null) {
            Log.e(TAG, "cannot connect to the browser");
            p.destroy();
            return;
        }
        Log.i(TAG, "connected to the browser after " + (SystemClock.uptimeMillis() - t0) + " ms");
        Wire.Reader reader;
        try {
            reader = new Wire.Reader(s);
            // Publish sock/out and write HELLO plus the latest CONFIG,
            // LIFECYCLE and queued intents atomically under (this, outLock)
            // so no concurrent send() can precede HELLO and no stale
            // CONFIG/LIFECYCLE can overtake a newer one from the UI thread.
            synchronized (this) {
                if (child != p) {
                    try { s.close(); } catch (Exception ignored) { }
                    return;
                }
                synchronized (outLock) {
                    sock = s;
                    out = s.getOutputStream();
                    if (!sendLocked(Wire.S_HELLO, new Wire.Enc().u32(Wire.VERSION).u32(android.os.Build.VERSION.SDK_INT).str(token).done())) {
                        throw new java.io.IOException("HELLO write failed");
                    }
                    if (lastConfig != null) sendLocked(Wire.S_CONFIG, lastConfig);
                    if (lifecycle >= 0) sendLocked(Wire.S_LIFECYCLE, new Wire.Enc().u32(lifecycle).done());
                    for (byte[] m : queued) sendLocked(Wire.S_INTENT, m);
                    queued.clear();
                }
            }
        } catch (Exception e) {
            Log.e(TAG, "socket", e);
            closeSocket();
            p.destroy();
            return;
        }
        lastAdj = Integer.MIN_VALUE;
        main.post(oomPoll);
        readLoop(s, reader);
    }

    private void closeSocket() {
        synchronized (outLock) {
            LocalSocket s = sock;
            sock = null;
            out = null;
            if (s != null) try { s.shutdownInput(); s.close(); } catch (Exception ignored) { }
        }
    }

    boolean connected() { return sock != null; }

    /** Sends a message; false when there is no connection. Thread-safe. */
    boolean send(int type, byte[] p, FileDescriptor... fds) {
        synchronized (outLock) {
            return sendLocked(type, p, fds);
        }
    }

    /** Caller must hold outLock. */
    private boolean sendLocked(int type, byte[] p, FileDescriptor... fds) {
        if (p.length > Wire.MAX_PAYLOAD || fds.length > Wire.MAX_FDS) return false;
        if (out == null) return false;
        try {
            if (fds.length > 0) sock.setFileDescriptorsForSend(fds);
            byte[] m = new byte[Wire.HEADER + p.length];
            System.arraycopy(Wire.header(type, fds.length, p.length), 0, m, 0, Wire.HEADER);
            System.arraycopy(p, 0, m, Wire.HEADER, p.length);
            out.write(m);
            out.flush();
            return true;
        } catch (Exception e) {
            Log.w(TAG, "send", e);
            return false;
        } finally {
            if (fds.length > 0) {
                try { sock.setFileDescriptorsForSend(null); } catch (Exception ignored) { }
            }
        }
    }

    int nextSeq() {
        synchronized (outLock) {
            if (++seq == 0) seq = 1;
            return seq;
        }
    }

    void sendConfig(byte[] cfg) {
        synchronized (this) {
            lastConfig = cfg;
            synchronized (outLock) {
                sendLocked(Wire.S_CONFIG, cfg);
            }
        }
    }

    /** Asks the current Activity to re-send its surface CONFIG (throttled), e.g. after a dropped frame or surface mismatch. */
    private final java.util.concurrent.atomic.AtomicLong lastResyncMs = new java.util.concurrent.atomic.AtomicLong();
    void requestResync() {
        long now = SystemClock.uptimeMillis();
        long prev = lastResyncMs.get();
        if (now - prev < 250 || !lastResyncMs.compareAndSet(prev, now)) return;
        ui(new ActRunnable() { void run(MainActivity a) { a.sendConfig(); } });
    }

    void sendLifecycle(int state) {
        synchronized (this) {
            lifecycle = state;
            synchronized (outLock) {
                sendLocked(Wire.S_LIFECYCLE, new Wire.Enc().u32(state).done());
            }
        }
        audio.lifecycle(state);
        capture.lifecycle(state);
        main.removeCallbacks(oomPoll);
        main.postDelayed(oomPoll, 500);
    }

    /**
     * The browser mirrors our oom_score_adj (it cannot read our /proc entry):
     * sent after lifecycle changes, then every 5 s while not in the foreground.
     */
    private int lastAdj = Integer.MIN_VALUE;
    private final Runnable oomPoll = new Runnable() { public void run() {
        int adj = readAdj();
        if (adj != Integer.MIN_VALUE && adj != lastAdj && send(Wire.S_OOM_ADJ, new Wire.Enc().u32(adj).done())) lastAdj = adj;
        if (lifecycle != 0) main.postDelayed(this, 5000);
    }};

    private static int readAdj() {
        try (BufferedReader r = new BufferedReader(new java.io.FileReader("/proc/self/oom_score_adj"))) {
            return Integer.parseInt(r.readLine().trim());
        } catch (Exception e) {
            return Integer.MIN_VALUE;
        }
    }

    /** VIEW (kind 1) or SEND (kind 2) text; queued until connected. */
    void sendIntent(int kind, String text) {
        byte[] m = new Wire.Enc().u32(kind).str(text).done();
        synchronized (this) {
            synchronized (outLock) {
                if (out == null) {
                    if (queued.size() < 16) queued.add(m);
                    return;
                }
                sendLocked(Wire.S_INTENT, m);
            }
        }
    }

    private void readLoop(LocalSocket s, Wire.Reader r) {
        try {
            while (true) {
                Wire.Msg m = r.next();
                try {
                    dispatch(m);
                } catch (RuntimeException e) {
                    Log.w(TAG, "message " + m.type + " ignored", e);
                    for (FileDescriptor fd : m.fds) Wire.closeQuietly(fd);
                }
            }
        } catch (Exception e) {
            Log.i(TAG, "connection ended: " + e.getMessage());
        } finally {
            r.closeQueued();
            presenter.reset();
            videoLayers.clearAll();
            capture.closeAll();
            if (secure) {
                secure = false;
                ui(new ActRunnable() { void run(MainActivity a) { a.setSecure(false); } });
            }
            synchronized (outLock) {
                if (sock == s) { sock = null; out = null; }
            }
        }
    }

    private void dispatch(Wire.Msg m) {
        // Only G_BUFFERS, G_REQUEST and G_OPEN_FILE accept file descriptors;
        // close any unexpected fds so a malformed message cannot leak them.
        if (m.type != Wire.G_BUFFERS && m.type != Wire.G_REQUEST && m.type != Wire.G_OPEN_FILE) {
            for (FileDescriptor fd : m.fds) Wire.closeQuietly(fd);
        }
        Wire.Dec d = new Wire.Dec(m.payload);
        switch (m.type) {
            case Wire.G_HELLO:
                Log.i(TAG, "browser protocol " + d.u32() + ", pid " + d.u32());
                break;
            case Wire.G_BUFFERS: {
                int w = d.u32(), h = d.u32(), stride = d.u32(), gen = d.u32(), nbuf = d.u32(), size = d.u32();
                if (m.fds.length != 1) {
                    for (FileDescriptor fd : m.fds) Wire.closeQuietly(fd);
                    break;
                }
                presenter.map(w, h, stride, gen, nbuf, size, m.fds[0]);
                break;
            }
            case Wire.G_FRAME: {
                int gen = d.u32(), buf = d.u32(), x0 = d.u32(), y0 = d.u32(), x1 = d.u32(), y1 = d.u32(), s = d.u32();
                presenter.draw(gen, buf, s);
                send(Wire.S_ACK, new Wire.Enc().u32(gen).u32(buf).done()); // always, drawn or not
                break;
            }
            case Wire.G_TITLE:
                final String title = d.str(4096);
                ui(new ActRunnable() { void run(MainActivity a) { a.setBrowserTitle(title); } });
                break;
            case Wire.G_TEXT_INPUT: {
                final TextState st = TextState.read(d);
                ui(new ActRunnable() { void run(MainActivity a) { a.view.setTextState(st); } });
                break;
            }
            case Wire.G_CLIP_SET: {
                final String text = d.str(Wire.MAX_PAYLOAD);
                main.post(new Runnable() { public void run() {
                    ClipboardManager cm = (ClipboardManager) app.getSystemService(Context.CLIPBOARD_SERVICE);
                    cm.setPrimaryClip(ClipData.newPlainText("text", text));
                }});
                break;
            }
            case Wire.G_REQUEST: {
                int req = d.u32(), kind = d.u32(), flags = d.u32(), n = d.u32();
                if (n < 0 || n > 64) throw new IllegalArgumentException("bad request");
                String[] items = new String[n];
                byte[][] raw = new byte[n][];
                for (int i = 0; i < n; i++) { raw[i] = d.bytes(Wire.MAX_PAYLOAD); items[i] = new String(raw[i], StandardCharsets.UTF_8); }
                request(req, kind, flags, items, raw, m.fds);
                break;
            }
            case Wire.G_OPEN_URI:
                openURI(d.str(8192));
                break;
            case Wire.G_SHARE: {
                final String t = d.str(4096), text = d.str(Wire.MAX_PAYLOAD);
                main.post(new Runnable() { public void run() {
                    Intent i = new Intent(Intent.ACTION_SEND).setType("text/plain").putExtra(Intent.EXTRA_TEXT, text);
                    if (!t.isEmpty()) i.putExtra(Intent.EXTRA_SUBJECT, t);
                    startActivity(Intent.createChooser(i, null));
                }});
                break;
            }
            case Wire.G_NOTIFY: {
                int id = d.u32(), flags = d.u32();
                notifyShow(id, flags, d.str(4096), d.str(16384), d.str(4096));
                break;
            }
            case Wire.G_NOTIFY_DONE:
                notificationManager().cancel(TAG, d.u32());
                break;
            case Wire.G_FULLSCREEN: {
                final boolean on = d.u32() != 0;
                ui(new ActRunnable() { void run(MainActivity a) { a.setFullscreen(on); } });
                break;
            }
            case Wire.G_LOG:
                Log.i(TAG + "-go", d.str(Wire.MAX_PAYLOAD));
                break;
            case Wire.G_MOVE_TO_BACK:
                ui(new ActRunnable() { void run(MainActivity a) { a.moveTaskToBack(true); } });
                break;
            case Wire.G_HAPTIC:
                ui(new ActRunnable() { void run(MainActivity a) { a.view.performHapticFeedback(android.view.HapticFeedbackConstants.LONG_PRESS); } });
                break;
            case Wire.G_OPEN_FILE: {
                String mime = d.str(200), name = d.str(1024);
                if (m.fds.length != 1 || !isRegularFile(m.fds[0])) {
                    for (FileDescriptor fd : m.fds) Wire.closeQuietly(fd);
                    break;
                }
                String type = viewType(mime, name);
                if (Intents.blockedOpenType(type, name)) {
                    Wire.closeQuietly(m.fds[0]);
                    break;
                }
                openFile(type, name, m.fds[0]);
                break;
            }
            case Wire.G_VIDEO_LAYERS:
                videoLayers.update(VideoLayerSpec.parse(m.payload));
                break;
            case Wire.G_SECURE: {
                final boolean on = d.u32() != 0;
                secure = on;
                ui(new ActRunnable() { void run(MainActivity a) { a.setSecure(on); } });
                break;
            }
            default:
                break;
        }
    }

    /** Runs code that needs the Activity on the UI thread, if one is attached. */
    abstract static class ActRunnable { abstract void run(MainActivity a); }

    void ui(final ActRunnable r) {
        main.post(new Runnable() { public void run() {
            MainActivity a = act;
            if (a != null && !a.isDestroyed()) r.run(a);
        }});
    }

    private void startActivity(Intent i) {
        try {
            MainActivity a = act;
            if (a != null) a.startActivity(i);
            else app.startActivity(i.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK));
        } catch (ActivityNotFoundException e) {
            Log.i(TAG, "no app for " + i);
            if (act != null) act.toast(Str.get(app, "no_app", "No app can open this"));
        }
    }

    // ---- debug dumps ---------------------------------------------------

    /**
     * Writes a browser dump for `adb shell dumpsys activity
     * org.ombrine.browser/.MainActivity ombrine-heap|ombrine-mem|ombrine-cpu` (only DUMP
     * permission holders reach Activity.dump). The browser writes into a pipe;
     * the heap profile (pprof, binary) comes out base64-encoded between markers.
     */
    void debugDump(String what, PrintWriter w) {
        if ("ombrine-video".equals(what)) {
            videoLayers.dump(w);
            MediaLink.get(this).dumpStats(w);
            return;
        }
        if (what != null && what.startsWith("ombrine-media")) {
            MediaLink.get(this).debug(what, w); // fault injection for the media service
            return;
        }
        int kind = "ombrine-heap".equals(what) ? 1 : "ombrine-mem".equals(what) ? 2 : "ombrine-cpu".equals(what) ? 3 : 0;
        if (kind == 0) {
            w.println("ombrine: dump args: ombrine-heap | ombrine-mem | ombrine-cpu");
            return;
        }
        ParcelFileDescriptor[] p = null;
        try {
            p = ParcelFileDescriptor.createPipe();
            if (!send(Wire.S_DEBUG, new Wire.Enc().u32(kind).done(), p[1].getFileDescriptor())) {
                w.println("ombrine: the browser is not connected");
                return;
            }
            p[1].close();
            p[1] = null;
            java.io.ByteArrayOutputStream b = new java.io.ByteArrayOutputStream();
            try (InputStream in = new ParcelFileDescriptor.AutoCloseInputStream(p[0])) {
                p[0] = null;
                byte[] buf = new byte[64 << 10];
                for (int n; (n = in.read(buf)) > 0 && b.size() < (64 << 20); ) b.write(buf, 0, n);
            }
            if (kind == 1 || kind == 3) {
                String tag = kind == 1 ? "HEAP" : "CPU";
                w.println("-----BEGIN OMBRINE " + tag + " PROFILE-----");
                w.print(android.util.Base64.encodeToString(b.toByteArray(), android.util.Base64.DEFAULT));
                w.println("-----END OMBRINE " + tag + " PROFILE-----");
            } else {
                w.print(b.toString("UTF-8"));
            }
        } catch (Exception e) {
            w.println("ombrine: dump failed: " + e);
        } finally {
            if (p != null) for (ParcelFileDescriptor f : p) if (f != null) try { f.close(); } catch (Exception ignored) { }
        }
    }

    // ---- requests ------------------------------------------------------

    void reply(int req, int status, String[] items, FileDescriptor... fds) {
        Wire.Enc e = new Wire.Enc().u32(req).u32(status).u32(items.length);
        for (String s : items) e.str(s);
        send(Wire.S_REPLY, e.done(), fds);
    }

    void replyBytes(int req, byte[] item) {
        send(Wire.S_REPLY, new Wire.Enc().u32(req).u32(Wire.OK).u32(1).bytes(item).done());
    }

    void replyError(int req, int status, String msg) {
        reply(req, status, msg == null ? new String[0] : new String[]{msg});
    }

    private void request(final int req, int kind, final int flags, final String[] items, final byte[][] raw,
                         final FileDescriptor[] fds) {
        if (kind != Wire.REQ_DOWNLOAD && kind != Wire.REQ_OPEN_FILE && kind != Wire.REQ_AUDIO
                && kind != Wire.REQ_AUDIO_CAPTURE && kind != Wire.REQ_VIDEO_CAPTURE) {
            for (FileDescriptor fd : fds) Wire.closeQuietly(fd);
        }
        switch (kind) {
            case Wire.REQ_CLIPBOARD:
                main.post(new Runnable() { public void run() {
                    ClipboardManager cm = (ClipboardManager) app.getSystemService(Context.CLIPBOARD_SERVICE);
                    ClipData c = cm.getPrimaryClip();
                    CharSequence t = c != null && c.getItemCount() > 0 ? c.getItemAt(0).coerceToText(app) : null;
                    reply(req, Wire.OK, new String[]{t == null ? "" : t.toString()});
                }});
                break;
            case Wire.REQ_PROTECT:
            case Wire.REQ_UNPROTECT:
                if (items.length != 2) { replyError(req, Wire.ERROR, "bad keystore request"); return; }
                final boolean protect = kind == Wire.REQ_PROTECT;
                bg.execute(new Runnable() { public void run() { keystore(req, protect, items[0], raw[1]); } });
                break;
            case Wire.REQ_OPEN_FILES:
            case Wire.REQ_CREATE:
            case Wire.REQ_DEFAULT_BROWSER: {
                final int k = kind;
                main.post(new Runnable() { public void run() {
                    MainActivity a = act;
                    if (a == null) { replyError(req, Wire.ERROR, "no window"); return; }
                    a.startPicker(req, k, flags, items);
                }});
                break;
            }
            case Wire.REQ_DOWNLOAD:
                if (items.length != 2 || fds.length != 1 || !isRegularFile(fds[0])) {
                    for (FileDescriptor fd : fds) Wire.closeQuietly(fd);
                    replyError(req, Wire.ERROR, "bad download request");
                    return;
                }
                bg.execute(new Runnable() { public void run() { publish(req, items[0], items[1], fds[0]); } });
                break;
            case Wire.REQ_MEDIA:
            case Wire.REQ_MEDIA_STOP:
                MediaLink.get(this).request(req, kind, items); // the media service (MediaLink.java)
                break;
            case Wire.REQ_AUDIO:
                if (fds.length != 1 || !isStreamSocket(fds[0])) {
                    for (FileDescriptor fd : fds) Wire.closeQuietly(fd);
                    replyError(req, Wire.ERROR, "bad audio request");
                    return;
                }
                audio.open(req, flags, items, fds[0]); // Audio.java
                break;
            case Wire.REQ_CAPTURE_DEVICES:
                capture.listDevices(req);
                break;
            case Wire.REQ_CAPTURE_PERM:
                capture.requestPermission(req, items);
                break;
            case Wire.REQ_AUDIO_CAPTURE:
                if (fds.length != 1 || !isStreamSocket(fds[0])) {
                    for (FileDescriptor fd : fds) Wire.closeQuietly(fd);
                    replyError(req, Wire.ERROR, "bad audio capture request");
                    return;
                }
                capture.openAudio(req, flags, items, fds[0]);
                break;
            case Wire.REQ_VIDEO_CAPTURE:
                if (fds.length != 1 || !isStreamSocket(fds[0])) {
                    for (FileDescriptor fd : fds) Wire.closeQuietly(fd);
                    replyError(req, Wire.ERROR, "bad video capture request");
                    return;
                }
                capture.openVideo(req, flags, items, fds[0]);
                break;
            case Wire.REQ_OPEN_FILE:
                if (items.length != 2 || fds.length != 1 || !isRegularFile(fds[0])) {
                    for (FileDescriptor fd : fds) Wire.closeQuietly(fd);
                    replyError(req, Wire.ERROR, "bad open request");
                    return;
                }
                String type = viewType(items[0], items[1]);
                if (Intents.blockedOpenType(type, items[1])) {
                    Wire.closeQuietly(fds[0]);
                    replyError(req, Wire.ERROR, "file type not openable");
                    return;
                }
                if (!canView(type)) {
                    Wire.closeQuietly(fds[0]);
                    replyError(req, Wire.NOT_FOUND, null);
                    return;
                }
                reply(req, Wire.OK, new String[0]); // at once: the copy can take a while
                openFile(type, items[1], fds[0]);
                break;
            default:
                replyError(req, Wire.ERROR, "unknown request " + kind);
        }
    }

    /** Sends the documents the user picked (ACTION_OPEN_DOCUMENT) as fds. */
    void replyDocuments(final int req, final List<Uri> uris, final String mode) {
        bg.execute(new Runnable() { public void run() {
            ContentResolver cr = app.getContentResolver();
            List<String> names = new ArrayList<>();
            List<ParcelFileDescriptor> pfds = new ArrayList<>();
            try {
                for (Uri u : uris) {
                    if (pfds.size() >= Wire.MAX_FDS) break;
                    ParcelFileDescriptor pfd = cr.openFileDescriptor(u, mode);
                    if (pfd == null) continue;
                    pfds.add(pfd);
                    names.add(displayName(cr, u));
                }
                FileDescriptor[] fds = new FileDescriptor[pfds.size()];
                for (int i = 0; i < fds.length; i++) fds[i] = pfds.get(i).getFileDescriptor();
                reply(req, Wire.OK, names.toArray(new String[0]), fds);
            } catch (Exception e) {
                Log.w(TAG, "documents", e);
                replyError(req, Wire.ERROR, e.toString());
            } finally {
                for (ParcelFileDescriptor p : pfds) try { p.close(); } catch (Exception ignored) { }
            }
        }});
    }

    private static String displayName(ContentResolver cr, Uri u) {
        try (Cursor c = cr.query(u, new String[]{OpenableColumns.DISPLAY_NAME}, null, null, null)) {
            if (c != null && c.moveToFirst() && !c.isNull(0)) {
                return Intents.clipText(c.getString(0), Intents.MAX_DISPLAY_NAME);
            }
        } catch (Exception ignored) { }
        String s = u.getLastPathSegment();
        return s == null ? "file" : Intents.clipText(s, Intents.MAX_DISPLAY_NAME);
    }

    /**
     * Copies a finished download (read-only fd from the browser) into the
     * public Downloads collection. The entry stays pending, invisible to
     * other apps, until the copy is complete; on failure it is deleted.
     */
    private void publish(int req, String name, String mime, FileDescriptor src) {
        ContentResolver cr = app.getContentResolver();
        Uri u = null;
        String safe = Shares.safeName(name);
        try {
            ContentValues v = new ContentValues();
            v.put(MediaStore.Downloads.DISPLAY_NAME, safe);
            v.put(MediaStore.Downloads.MIME_TYPE, mime.isEmpty() ? "application/octet-stream" : mime);
            v.put(MediaStore.Downloads.IS_PENDING, 1);
            u = cr.insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, v);
            if (u == null) throw new java.io.IOException("MediaStore refused the download");
            try (java.io.OutputStream out = cr.openOutputStream(u, "w")) {
                if (out == null) throw new java.io.IOException("cannot write " + u);
                byte[] buf = new byte[256 << 10];
                long total = 0;
                for (int n; (n = Os.read(src, buf, 0, buf.length)) > 0; ) {
                    total += n;
                    if (total > Shares.MAX_BYTES) throw new java.io.IOException("download too large");
                    out.write(buf, 0, n);
                }
            }
            v.clear();
            v.put(MediaStore.Downloads.IS_PENDING, 0);
            cr.update(u, v, null, null);
            reply(req, Wire.OK, new String[]{u.toString()});
            final String shown = safe;
            ui(new ActRunnable() { void run(MainActivity a) { a.toast(Str.get(a, "saved_download", "Saved to Downloads: %1$s", shown)); } });
        } catch (Exception e) {
            Log.w(TAG, "publish download", e);
            if (u != null) try { cr.delete(u, null, null); } catch (Exception ignored) { }
            replyError(req, Wire.ERROR, e.toString());
        } finally {
            Wire.closeQuietly(src);
        }
    }

    // ---- Keystore ------------------------------------------------------

    private static final String KEY_ALIAS = "ombrine-vault-v1";

    /**
     * Wraps (or unwraps) the password vault's data key with an AES-256-GCM
     * key that never leaves the Android Keystore. The vault id is the
     * associated data. Blob: version byte 1, 12-byte IV, ciphertext+tag.
     */
    private void keystore(int req, boolean protect, String id, byte[] data) {
        if (id == null || id.isEmpty() || id.length() > 64 || data == null || data.length == 0 || data.length > 8192) {
            replyError(req, Wire.ERROR, "bad keystore request");
            return;
        }
        try {
            KeyStore ks = KeyStore.getInstance("AndroidKeyStore");
            ks.load(null);
            SecretKey key = (SecretKey) ks.getKey(KEY_ALIAS, null);
            if (key == null) {
                if (!protect) { replyError(req, Wire.NOT_FOUND, null); return; }
                KeyGenerator kg = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore");
                kg.init(new KeyGenParameterSpec.Builder(KEY_ALIAS, KeyProperties.PURPOSE_ENCRYPT | KeyProperties.PURPOSE_DECRYPT)
                        .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                        .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                        .setKeySize(256)
                        .build());
                key = kg.generateKey();
            }
            Cipher c = Cipher.getInstance("AES/GCM/NoPadding");
            byte[] aad = id.getBytes(StandardCharsets.UTF_8);
            if (protect) {
                c.init(Cipher.ENCRYPT_MODE, key);
                c.updateAAD(aad);
                byte[] ct = c.doFinal(data);
                byte[] iv = c.getIV();
                if (iv.length != 12) throw new IllegalStateException("unexpected IV length");
                byte[] blob = new byte[1 + 12 + ct.length];
                blob[0] = 1;
                System.arraycopy(iv, 0, blob, 1, 12);
                System.arraycopy(ct, 0, blob, 13, ct.length);
                replyBytes(req, blob);
            } else {
                if (data.length < 1 + 12 + 16 || data[0] != 1) { replyError(req, Wire.ERROR, "unknown blob format"); return; }
                c.init(Cipher.DECRYPT_MODE, key, new GCMParameterSpec(128, data, 1, 12));
                c.updateAAD(aad);
                replyBytes(req, c.doFinal(data, 13, data.length - 13));
            }
        } catch (Exception e) {
            Log.w(TAG, "keystore", e);
            replyError(req, Wire.ERROR, e.getClass().getSimpleName());
        }
    }

    // ---- notifications, opening things ----------------------------------

    private NotificationManager notificationManager() {
        return (NotificationManager) app.getSystemService(Context.NOTIFICATION_SERVICE);
    }

    private void notifyShow(final int id, int flags, String title, String body, String source) {
        NotificationManager nm = notificationManager();
        if (!nm.areNotificationsEnabled()) {
            send(Wire.S_NOTIFY_EVENT, new Wire.Enc().u32(id).u32(3).done()); // failed: in-window toast
            ui(new ActRunnable() { void run(MainActivity a) { a.askNotificationPermission(); } });
            return;
        }
        String ch = (flags & 1) != 0 ? "web-silent" : "web";
        if (nm.getNotificationChannel(ch) == null) {
            NotificationChannel c = new NotificationChannel(ch, (flags & 1) != 0 ? Str.get(app, "channel_web_silent", "Silent site notifications") : Str.get(app, "channel_web", "Site notifications"),
                    (flags & 1) != 0 ? NotificationManager.IMPORTANCE_LOW : NotificationManager.IMPORTANCE_DEFAULT);
            nm.createNotificationChannel(c);
        }
        Intent click = new Intent(app, MainActivity.class).setAction("org.ombrine.browser.NOTIFICATION")
                .putExtra("notification", id).putExtra("token", notifyToken);
        Intent del = new Intent(app, NotifyReceiver.class).putExtra("notification", id);
        int pf = PendingIntent.FLAG_IMMUTABLE | PendingIntent.FLAG_UPDATE_CURRENT;
        Notification n = new Notification.Builder(app, ch)
                .setSmallIcon(android.R.drawable.ic_dialog_info)
                .setContentTitle(title)
                .setContentText(body)
                .setSubText(source)
                .setStyle(new Notification.BigTextStyle().bigText(body))
                .setAutoCancel(true)
                .setContentIntent(PendingIntent.getActivity(app, id, click, pf))
                .setDeleteIntent(PendingIntent.getBroadcast(app, id, del, pf))
                .build();
        nm.notify(TAG, id, n);
    }

    boolean validNotifyToken(String tok) { return Intents.validNotifyToken(notifyToken, tok); }

    void notificationEvent(int id, int event) {
        send(Wire.S_NOTIFY_EVENT, new Wire.Enc().u32(id).u32(event).done());
    }

    private static final List<String> OPEN_SCHEMES = Arrays.asList("mailto", "tel", "sms", "smsto", "geo", "market", "http", "https");

    private void openURI(String uri) {
        final Uri u = Uri.parse(uri);
        if (u.getScheme() == null || !OPEN_SCHEMES.contains(u.getScheme().toLowerCase(Locale.ROOT))) return;
        main.post(new Runnable() { public void run() {
            startActivity(new Intent(Intent.ACTION_VIEW, u).addCategory(Intent.CATEGORY_BROWSABLE));
        }});
    }

    /** Whether fd is a regular file (REQ_DOWNLOAD, REQ_OPEN_FILE, G_OPEN_FILE). */
    private static boolean isRegularFile(FileDescriptor fd) {
        if (fd == null) return false;
        try {
            return android.system.OsConstants.S_ISREG(Os.fstat(fd).st_mode);
        } catch (Exception e) {
            return false;
        }
    }

    /** Whether fd is a socket (REQUEST 11's audio stream: the browser's socketpair end). */
    private static boolean isStreamSocket(FileDescriptor fd) {
        try {
            return android.system.OsConstants.S_ISSOCK(Os.fstat(fd).st_mode);
        } catch (Exception e) {
            return false;
        }
    }

    private static String viewType(String mime, String name) {
        if (mime != null && !mime.isEmpty() && !mime.equals("application/octet-stream")) return mime;
        int dot = name.lastIndexOf('.');
        String t = dot < 0 ? null
                : android.webkit.MimeTypeMap.getSingleton().getMimeTypeFromExtension(name.substring(dot + 1).toLowerCase(Locale.ROOT));
        return t != null ? t : "application/octet-stream";
    }

    /** Whether an installed app views content of this MIME type (the manifest's <queries> makes them visible). */
    private boolean canView(String mime) {
        Intent i = new Intent(Intent.ACTION_VIEW).setDataAndType(FilesProvider.uriFor("00000000000000000000000000000000", "file"), mime);
        try {
            return !app.getPackageManager().queryIntentActivities(i, android.content.pm.PackageManager.MATCH_DEFAULT_ONLY).isEmpty();
        } catch (RuntimeException e) {
            return true; // let startActivity decide
        }
    }

    /** Revokes and deletes the expired shares of cache/open, keeping at most keep (bg thread). */
    private void expireShares(int keep) {
        try {
            Shares.expire(new File(app.getCacheDir(), FilesProvider.DIR), System.currentTimeMillis(), Shares.MAX_AGE_MS, keep,
                    new Shares.Revoker() { public void revoke(String id, String name) {
                        Uri u = id == null ? FilesProvider.legacyUriFor(name) : FilesProvider.uriFor(id, name);
                        app.revokeUriPermission(u, Intent.FLAG_GRANT_READ_URI_PERMISSION);
                    }});
        } catch (RuntimeException e) {
            Log.w(TAG, "expire shares", e);
        }
    }

    /**
     * Copies a file the browser sent into a new share of cache/open (a fresh
     * directory and URI each time, never an earlier share's file: Shares) and
     * shows it with ACTION_VIEW through FilesProvider.
     */
    private void openFile(final String mime, final String name, final FileDescriptor fd) {
        if (fd == null) return;
        bg.execute(new Runnable() { public void run() {
            try {
                expireShares(Shares.MAX_SHARES - 1);
                Shares.Share s;
                try (InputStream in = new FileInputStream(fd)) {
                    s = Shares.create(new File(app.getCacheDir(), FilesProvider.DIR), name, in);
                }
                final Uri u = FilesProvider.uriFor(s.id, s.name);
                main.post(new Runnable() { public void run() {
                    startActivity(new Intent(Intent.ACTION_VIEW).setDataAndType(u, mime)
                            .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION));
                }});
            } catch (Exception e) {
                Log.w(TAG, "open file", e);
            } finally {
                Wire.closeQuietly(fd);
            }
        }});
    }

    // ---- network and locales --------------------------------------------

    private String[] networkInfo() {
        StringBuilder sb = new StringBuilder();
        String priv = "off";
        try {
            ConnectivityManager cm = (ConnectivityManager) app.getSystemService(Context.CONNECTIVITY_SERVICE);
            Network n = cm.getActiveNetwork();
            LinkProperties lp = n == null ? null : cm.getLinkProperties(n);
            if (lp != null) {
                for (InetAddress a : lp.getDnsServers()) {
                    if (sb.length() > 0) sb.append(',');
                    sb.append(a.getHostAddress());
                }
                if (lp.getPrivateDnsServerName() != null) priv = "hostname:" + lp.getPrivateDnsServerName();
                else if (lp.isPrivateDnsActive()) priv = "opportunistic";
            }
        } catch (Exception e) { Log.w(TAG, "dns", e); }
        return new String[]{sb.toString(), priv};
    }

    private void watchNetwork() {
        try {
            ConnectivityManager cm = (ConnectivityManager) app.getSystemService(Context.CONNECTIVITY_SERVICE);
            cm.registerDefaultNetworkCallback(new ConnectivityManager.NetworkCallback() {
                @Override public void onLinkPropertiesChanged(Network n, LinkProperties lp) { sendNetwork(); }
                @Override public void onCapabilitiesChanged(Network n, NetworkCapabilities c) { sendNetwork(); }
            });
        } catch (Exception e) { Log.w(TAG, "network callback", e); }
    }

    private String lastNetwork = "";

    private void sendNetwork() {
        String[] n = networkInfo();
        boolean metered = false;
        try {
            ConnectivityManager cm = (ConnectivityManager) app.getSystemService(Context.CONNECTIVITY_SERVICE);
            metered = cm.isActiveNetworkMetered();
        } catch (Exception ignored) { }
        String key = n[0] + "|" + n[1] + "|" + metered;
        synchronized (this) {
            if (key.equals(lastNetwork)) return;
            lastNetwork = key;
        }
        send(Wire.S_NETWORK, new Wire.Enc().str(n[0]).str(n[1]).u32(metered ? 1 : 0).done());
    }

    static String locales() {
        android.os.LocaleList l = android.os.LocaleList.getDefault();
        StringBuilder sb = new StringBuilder();
        for (int i = 0; i < l.size() && i < 16; i++) {
            if (i > 0) sb.append(',');
            sb.append(l.get(i).toLanguageTag());
        }
        return sb.toString();
    }

    void sendLocales() {
        send(Wire.S_LOCALES, new Wire.Enc().str(locales()).done());
    }
}
