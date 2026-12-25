package org.ombrine.browser;

import android.Manifest;
import android.app.Activity;
import android.app.ActivityManager;
import android.app.role.RoleManager;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.content.res.Configuration;
import android.graphics.Color;
import android.graphics.Rect;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.util.Log;
import android.view.Gravity;
import android.view.SurfaceHolder;
import android.view.View;
import android.view.Window;
import android.view.WindowInsets;
import android.view.WindowInsetsController;
import android.widget.Button;
import android.widget.FrameLayout;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

import java.util.ArrayList;
import java.util.List;
import java.util.Locale;

/**
 * The app's only Activity: a full-window GoView showing the Go browser.
 * It forwards lifecycle, configuration, insets, Back and incoming links to
 * the browser, and runs the system pickers the browser asks for. The
 * browser process itself belongs to Shell, which survives Activity
 * re-creation.
 */
public final class MainActivity extends Activity implements SurfaceHolder.Callback {
    Shell shell;
    GoView view;
    private FrameLayout root;
    private FrameLayout content;
    private FrameLayout videoContainer;
    private int surfW, surfH;
    private final int[] insets = new int[4];
    private int imeHeight;
    private boolean fullscreen;
    private String locales = "";

    @Override
    protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        shell = Shell.get(this);
        shell.act = this;
        locales = Shell.locales();
        Window win = getWindow();
        if (Build.VERSION.SDK_INT >= 30) {
            win.setDecorFitsSystemWindows(false);
        } else {
            win.getDecorView().setSystemUiVisibility(View.SYSTEM_UI_FLAG_LAYOUT_STABLE
                    | View.SYSTEM_UI_FLAG_LAYOUT_FULLSCREEN | View.SYSTEM_UI_FLAG_LAYOUT_HIDE_NAVIGATION);
        }
        win.setStatusBarColor(Color.TRANSPARENT);
        win.setNavigationBarColor(Color.TRANSPARENT);
        root = new FrameLayout(this);
        content = new FrameLayout(this);
        videoContainer = new FrameLayout(this);
        view = new GoView(this, shell);
        // GoView sits above video SurfaceViews (ZOrderMediaOverlay) with
        // premultiplied RGBA_8888 so punched transparent holes reveal the
        // hardware video layers underneath while overlays blend on top.
        view.setZOrderMediaOverlay(true);
        content.addView(videoContainer, new FrameLayout.LayoutParams(-1, -1));
        content.addView(view, new FrameLayout.LayoutParams(-1, -1));
        root.addView(content, new FrameLayout.LayoutParams(-1, -1));
        root.setOnApplyWindowInsetsListener(new View.OnApplyWindowInsetsListener() {
            public WindowInsets onApplyWindowInsets(View v, WindowInsets ins) { applyInsets(ins); return WindowInsets.CONSUMED; }
        });
        setContentView(root);
        applyTheme();
        if (shell.secure) setSecure(true);
        view.getHolder().setFormat(android.graphics.PixelFormat.RGBA_8888);
        view.getHolder().addCallback(this);
        shell.videoLayers.attach(videoContainer);
        if (Build.VERSION.SDK_INT >= 33) {
            getOnBackInvokedDispatcher().registerOnBackInvokedCallback(android.window.OnBackInvokedDispatcher.PRIORITY_DEFAULT,
                    new android.window.OnBackInvokedCallback() { public void onBackInvoked() { back(); } });
        }
        // a re-created Activity (saved != null) must not replay its intent
        String url = saved == null ? linkOf(getIntent()) : null;
        if (saved == null && url == null) forwardIntent(getIntent());
        if (shell.running()) {
            if (url != null) shell.sendIntent(1, url);
        } else {
            shell.start(url);
        }
    }

    // ---- insets, theme, configuration -----------------------------------------

    /** Keeps the surface clear of the system bars, cutout and keyboard. */
    private void applyInsets(WindowInsets ins) {
        int l, t, r, b, ime;
        if (Build.VERSION.SDK_INT >= 30) {
            int types = WindowInsets.Type.displayCutout() | (fullscreen ? 0 : WindowInsets.Type.systemBars());
            android.graphics.Insets i = ins.getInsets(types);
            android.graphics.Insets k = ins.getInsets(WindowInsets.Type.ime());
            l = i.left; t = i.top; r = i.right; b = Math.max(i.bottom, k.bottom);
            ime = k.bottom;
        } else {
            l = ins.getSystemWindowInsetLeft(); t = ins.getSystemWindowInsetTop();
            r = ins.getSystemWindowInsetRight(); b = ins.getSystemWindowInsetBottom();
            ime = Math.max(0, b - ins.getStableInsetBottom());
            if (fullscreen) { t = 0; b = ime; }
        }
        insets[0] = l; insets[1] = t; insets[2] = r; insets[3] = b;
        imeHeight = ime;
        FrameLayout.LayoutParams lp = (FrameLayout.LayoutParams) content.getLayoutParams();
        if (lp.leftMargin != l || lp.topMargin != t || lp.rightMargin != r || lp.bottomMargin != b) {
            lp.setMargins(l, t, r, b);
            content.setLayoutParams(lp); // a new surface size follows: surfaceChanged sends CONFIG
        }
    }

    private boolean dark() {
        return (getResources().getConfiguration().uiMode & Configuration.UI_MODE_NIGHT_MASK) == Configuration.UI_MODE_NIGHT_YES;
    }

    /** The window background behind the bars and the bar icon colours follow the system theme. */
    private void applyTheme() {
        boolean d = dark();
        root.setBackgroundColor(d ? 0xff202124 : 0xffffffff);
        if (Build.VERSION.SDK_INT >= 30) {
            WindowInsetsController c = getWindow().getInsetsController();
            if (c != null) {
                int light = WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS | WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS;
                c.setSystemBarsAppearance(d ? 0 : light, light);
            }
        } else {
            View dv = getWindow().getDecorView();
            int f = dv.getSystemUiVisibility();
            f = d ? f & ~(View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR | View.SYSTEM_UI_FLAG_LIGHT_NAVIGATION_BAR)
                  : f | View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR | View.SYSTEM_UI_FLAG_LIGHT_NAVIGATION_BAR;
            dv.setSystemUiVisibility(f);
        }
    }

    void sendConfig() {
        if (shell.act != this || surfW <= 0 || surfH <= 0) return;
        Configuration c = getResources().getConfiguration();
        int sw, sh;
        if (Build.VERSION.SDK_INT >= 30) {
            Rect b = getWindowManager().getMaximumWindowMetrics().getBounds();
            sw = b.width(); sh = b.height();
        } else {
            android.util.DisplayMetrics m = new android.util.DisplayMetrics();
            getWindowManager().getDefaultDisplay().getRealMetrics(m);
            sw = m.widthPixels; sh = m.heightPixels;
        }
        shell.sendConfig(new Wire.Enc().u32(surfW).u32(surfH)
                .u32(getResources().getDisplayMetrics().densityDpi * 1000)
                .u32(Math.round(c.fontScale * 1000)).u32(dark() ? 1 : 0).u32(sw).u32(sh)
                .u32(insets[0]).u32(insets[1]).u32(insets[2]).u32(insets[3]).u32(imeHeight)
                .u32(c.orientation).done());
    }

    @Override
    public void onConfigurationChanged(Configuration c) {
        super.onConfigurationChanged(c);
        if (shell.act != this) return;
        applyTheme();
        sendConfig();
        String l = Shell.locales();
        if (!l.equals(locales)) {
            locales = l;
            shell.sendLocales();
        }
    }

    // ---- surface ---------------------------------------------------------------

    @Override public void surfaceCreated(SurfaceHolder h) { }

    @Override
    public void surfaceChanged(SurfaceHolder h, int format, int w, int hh) {
        if (shell.act != this) return;
        surfW = w;
        surfH = hh;
        shell.presenter.setSurface(h.getSurface(), w, hh);
        shell.videoLayers.setViewport(w, hh);
        sendConfig();
    }

    @Override
    public void surfaceDestroyed(SurfaceHolder h) {
        shell.presenter.clearSurface(h.getSurface());
    }

    // ---- lifecycle -------------------------------------------------------------

    @Override protected void onStart() {
        super.onStart();
        if (shell.act == null && !isFinishing() && !isDestroyed()) shell.act = this;
        if (shell.act != this) return;
        shell.sendLifecycle(3);
    }
    @Override protected void onResume() { super.onResume(); if (shell.act == this) shell.sendLifecycle(0); }
    @Override protected void onPause() { super.onPause(); if (shell.act == this) shell.sendLifecycle(1); }
    @Override protected void onStop() { super.onStop(); if (shell.act == this) shell.sendLifecycle(2); } // the browser saves its session now

    @Override
    public void onTrimMemory(int level) {
        super.onTrimMemory(level);
        shell.send(Wire.S_TRIM, new Wire.Enc().u32(level).done());
    }

    @Override
    public void dump(String prefix, java.io.FileDescriptor fd, java.io.PrintWriter writer, String[] args) {
        if (args != null && args.length > 0 && args[0].startsWith("ombrine-")) {
            shell.debugDump(args[0], writer);
            writer.flush();
            return;
        }
        super.dump(prefix, fd, writer, args);
    }

    @Override
    protected void onDestroy() {
        super.onDestroy();
        // only the shell's current Activity stops the browser: an older one
        // finishing late (singleTask relaunch, package update) must not
        // stop the browser a newer one started
        boolean current = shell.act == this;
        shell.videoLayers.detach(videoContainer);
        cancelPendingPerms();
        if (current) shell.act = null;
        if (isFinishing() && current) shell.stop();
    }

    @SuppressWarnings("deprecation")
    @Override
    public void onBackPressed() { back(); } // API < 33

    private void back() {
        if (!shell.connected()) { moveTaskToBack(true); return; }
        shell.send(Wire.S_BACK, new byte[0]); // the browser may answer MOVE_TO_BACK
    }

    // ---- intents -----------------------------------------------------------------

    @Override
    protected void onNewIntent(Intent it) {
        super.onNewIntent(it);
        String url = linkOf(it);
        if (url != null) shell.sendIntent(1, url);
        else forwardIntent(it);
    }

    /** The http(s) link of a VIEW intent, else null. */
    private static String linkOf(Intent it) {
        if (it == null) return null;
        try {
            if (!Intent.ACTION_VIEW.equals(it.getAction()) || it.getData() == null) return null;
            return Intents.validWebURL(it.getData().toString());
        } catch (RuntimeException e) {
            Log.w(Shell.TAG, "bad VIEW intent", e);
            return null;
        }
    }

    private void forwardIntent(Intent it) {
        if (it == null) return;
        try {
            String action = it.getAction();
            if (action == null) return;
            switch (action) {
                case Intent.ACTION_SEND: {
                    CharSequence t = it.getCharSequenceExtra(Intent.EXTRA_TEXT);
                    if (t != null && t.length() > 0) shell.sendIntent(2, Intents.clipText(t.toString(), Intents.MAX_TEXT_LEN));
                    break;
                }
                case Intent.ACTION_WEB_SEARCH: {
                    String q = it.getStringExtra(android.app.SearchManager.QUERY);
                    if (q != null && !q.isEmpty()) shell.sendIntent(2, Intents.clipText(q, Intents.MAX_TEXT_LEN));
                    break;
                }
                case "org.ombrine.browser.NOTIFICATION": {
                    if (!shell.validNotifyToken(it.getStringExtra("token"))) return;
                    int id = it.getIntExtra("notification", 0);
                    if (id != 0) shell.notificationEvent(id, 1);
                    break;
                }
            }
        } catch (RuntimeException e) {
            // Exported Activity: crafted Parcelable extras must not crash the shell.
            Log.w(Shell.TAG, "bad intent", e);
        }
    }

    // ---- pickers (requests that need an Activity) ---------------------------------

    private static final int PICK_BASE = 0x4000;
    private final android.util.SparseIntArray pickReq = new android.util.SparseIntArray(); // request code -> browser req
    private final android.util.SparseIntArray pickKind = new android.util.SparseIntArray();
    private int nextPick;

    void startPicker(int req, int kind, int flags, String[] items) {
        Intent it;
        switch (kind) {
            case Wire.REQ_OPEN_FILES:
                it = new Intent(Intent.ACTION_OPEN_DOCUMENT).addCategory(Intent.CATEGORY_OPENABLE).setType("*/*");
                if (items.length > 0) it.putExtra(Intent.EXTRA_MIME_TYPES, items);
                if ((flags & 1) != 0) it.putExtra(Intent.EXTRA_ALLOW_MULTIPLE, true);
                break;
            case Wire.REQ_CREATE:
                if (items.length != 2) { shell.replyError(req, Wire.ERROR, "bad request"); return; }
                it = new Intent(Intent.ACTION_CREATE_DOCUMENT).addCategory(Intent.CATEGORY_OPENABLE)
                        .setType(items[1].isEmpty() ? "application/octet-stream" : items[1])
                        .putExtra(Intent.EXTRA_TITLE, items[0]);
                break;
            case Wire.REQ_DEFAULT_BROWSER: {
                RoleManager rm = getSystemService(RoleManager.class);
                if (rm == null || !rm.isRoleAvailable(RoleManager.ROLE_BROWSER)) { shell.replyError(req, Wire.ERROR, "no browser role"); return; }
                if (rm.isRoleHeld(RoleManager.ROLE_BROWSER)) { shell.reply(req, Wire.OK, new String[0]); return; }
                it = rm.createRequestRoleIntent(RoleManager.ROLE_BROWSER);
                break;
            }
            default:
                shell.replyError(req, Wire.ERROR, "unknown picker");
                return;
        }
        int code = PICK_BASE + (nextPick++ & 0xfff);
        pickReq.put(code, req);
        pickKind.put(code, kind);
        try {
            startActivityForResult(it, code);
        } catch (Exception e) {
            pickReq.delete(code);
            shell.replyError(req, Wire.ERROR, e.toString());
        }
    }

    @Override
    protected void onActivityResult(int code, int result, Intent data) {
        int idx = pickReq.indexOfKey(code);
        if (idx < 0) { super.onActivityResult(code, result, data); return; }
        int req = pickReq.valueAt(idx), kind = pickKind.get(code);
        pickReq.delete(code);
        pickKind.delete(code);
        if (result != RESULT_OK) { shell.replyError(req, Wire.CANCELLED, null); return; }
        if (kind == Wire.REQ_DEFAULT_BROWSER) { shell.reply(req, Wire.OK, new String[0]); return; }
        List<Uri> uris = new ArrayList<>();
        if (data != null && data.getClipData() != null) {
            for (int i = 0; i < data.getClipData().getItemCount(); i++) uris.add(data.getClipData().getItemAt(i).getUri());
        } else if (data != null && data.getData() != null) {
            uris.add(data.getData());
        }
        if (uris.isEmpty()) { shell.replyError(req, Wire.CANCELLED, null); return; }
        shell.replyDocuments(req, uris, kind == Wire.REQ_CREATE ? "rw" : "r");
    }

    // ---- small services ---------------------------------------------------------------

    void setBrowserTitle(String title) {
        setTaskDescription(new ActivityManager.TaskDescription(title.isEmpty() ? null : title));
    }

    void setSecure(boolean on) {
        if (on) {
            getWindow().addFlags(android.view.WindowManager.LayoutParams.FLAG_SECURE);
        } else {
            getWindow().clearFlags(android.view.WindowManager.LayoutParams.FLAG_SECURE);
        }
    }

    void setFullscreen(boolean on) {
        fullscreen = on;
        if (Build.VERSION.SDK_INT >= 30) {
            WindowInsetsController c = getWindow().getInsetsController();
            if (c != null) {
                if (on) {
                    c.setSystemBarsBehavior(WindowInsetsController.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE);
                    c.hide(WindowInsets.Type.systemBars());
                } else {
                    c.show(WindowInsets.Type.systemBars());
                }
            }
        } else {
            View dv = getWindow().getDecorView();
            int f = dv.getSystemUiVisibility();
            int imm = View.SYSTEM_UI_FLAG_FULLSCREEN | View.SYSTEM_UI_FLAG_HIDE_NAVIGATION | View.SYSTEM_UI_FLAG_IMMERSIVE_STICKY;
            dv.setSystemUiVisibility(on ? f | imm : f & ~imm);
        }
        root.requestApplyInsets();
    }

    void toast(String s) { Toast.makeText(this, s, Toast.LENGTH_SHORT).show(); }

    private android.app.AlertDialog profileBusy;

    /**
     * The browser found its profile still locked by an earlier one that is
     * still closing, and runs a temporary private session: Retry stops that
     * one and starts again, Continue keeps the temporary session.
     */
    void showProfileBusy() {
        if (isFinishing() || (profileBusy != null && profileBusy.isShowing())) return;
        int theme = dark() ? android.R.style.Theme_DeviceDefault_Dialog_Alert : android.R.style.Theme_DeviceDefault_Light_Dialog_Alert;
        profileBusy = new android.app.AlertDialog.Builder(this, theme)
                .setMessage(Str.get(this, "profile_busy", "Ombrine is still closing. Your profile is in use, so this session is temporary and private: nothing will be saved."))
                .setPositiveButton(Str.get(this, "retry", "Retry"), new android.content.DialogInterface.OnClickListener() {
                    public void onClick(android.content.DialogInterface d, int which) { shell.retryProfile(); }
                })
                .setNegativeButton(Str.get(this, "continue_temporary", "Continue in a temporary session"), null)
                .setCancelable(true)
                .show();
    }

    private boolean askedNotifications;

    void askNotificationPermission() {
        if (Build.VERSION.SDK_INT >= 33 && !askedNotifications
                && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            askedNotifications = true;
            requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, 1);
        }
    }

    // ---- capture runtime permissions (camera, microphone) -------------------

    private static final int PERM_BASE = 0x5000;
    private static final class PendingPerm {
        final int req;
        final String perm;
        int code;
        PendingPerm(int req, String perm) { this.req = req; this.perm = perm; }
    }
    private final java.util.ArrayDeque<PendingPerm> permQueue = new java.util.ArrayDeque<>();
    private PendingPerm permActive;
    private int nextPermCode;

    void requestCapturePermission(int req, String perm) {
        if (checkSelfPermission(perm) == PackageManager.PERMISSION_GRANTED) {
            shell.reply(req, Wire.OK, new String[0]);
            return;
        }
        permQueue.add(new PendingPerm(req, perm));
        pumpCapturePerm();
    }

    private void pumpCapturePerm() {
        if (permActive != null) return;
        while (!permQueue.isEmpty()) {
            PendingPerm p = permQueue.poll();
            if (checkSelfPermission(p.perm) == PackageManager.PERMISSION_GRANTED) {
                shell.reply(p.req, Wire.OK, new String[0]);
                continue;
            }
            p.code = PERM_BASE + (nextPermCode++ & 0xfff);
            permActive = p;
            try {
                requestPermissions(new String[]{p.perm}, p.code);
            } catch (Exception e) {
                permActive = null;
                shell.replyError(p.req, Wire.CANCELLED, e.toString());
                continue;
            }
            return;
        }
    }

    private void cancelPendingPerms() {
        if (permActive != null) {
            shell.replyError(permActive.req, Wire.CANCELLED, "activity destroyed");
            permActive = null;
        }
        PendingPerm p;
        while ((p = permQueue.poll()) != null) {
            shell.replyError(p.req, Wire.CANCELLED, "activity destroyed");
        }
    }

    @Override
    public void onRequestPermissionsResult(int requestCode, String[] permissions, int[] grantResults) {
        if (permActive != null && requestCode == permActive.code) {
            PendingPerm p = permActive;
            permActive = null;
            boolean ok = grantResults != null && grantResults.length > 0
                    && grantResults[0] == PackageManager.PERMISSION_GRANTED;
            if (ok) shell.reply(p.req, Wire.OK, new String[0]);
            else shell.replyError(p.req, Wire.CANCELLED, "denied");
            pumpCapturePerm();
            return;
        }
        super.onRequestPermissionsResult(requestCode, permissions, grantResults);
    }

    /** The browser cannot run: show why, with a way to try again. */
    void showFatal(String text) {
        Log.e(Shell.TAG, text);
        LinearLayout box = new LinearLayout(this);
        box.setOrientation(LinearLayout.VERTICAL);
        box.setPadding(48, 160, 48, 48);
        TextView tv = new TextView(this);
        tv.setText(text);
        tv.setTextIsSelectable(true);
        tv.setTypeface(android.graphics.Typeface.MONOSPACE);
        Button retry = new Button(this);
        retry.setText(Str.get(this, "restart", "Restart Ombrine"));
        retry.setOnClickListener(new View.OnClickListener() {
            public void onClick(View v) { recreateContent(); shell.restart(); }
        });
        box.addView(retry, new LinearLayout.LayoutParams(-2, -2, Gravity.START));
        box.addView(tv);
        ScrollView sv = new ScrollView(this);
        sv.addView(box);
        shell.videoLayers.detach(videoContainer);
        root.removeAllViews();
        root.addView(sv, new FrameLayout.LayoutParams(-1, -1));
    }

    private void recreateContent() {
        root.removeAllViews();
        root.addView(content, new FrameLayout.LayoutParams(-1, -1));
        shell.videoLayers.attach(videoContainer);
        root.requestApplyInsets();
    }
}
