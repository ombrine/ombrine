package org.ombrine.browser;

import java.io.PrintWriter;
import java.util.ArrayList;
import java.util.Collections;
import java.util.HashMap;
import java.util.HashSet;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.Set;

import android.content.Context;
import android.graphics.Rect;
import android.os.Build;
import android.util.Log;
import android.view.Surface;
import android.view.SurfaceHolder;
import android.view.SurfaceView;
import android.view.View;
import android.widget.FrameLayout;

/**
 * Manages hardware video SurfaceViews behind GoView (punch-through overlay
 * model). GoView sits at ZOrderMediaOverlay with RGBA_8888; each playing
 * hardware video layer gets a default-z SurfaceView in MainActivity's
 * videoContainer behind GoView, positioned and clipped in device pixels.
 * Surface creation/destruction is forwarded to MediaService via MediaLink.
 *
 * UI-thread owned for View hierarchy mutations; latest specs and viewport
 * size survive Activity re-creation inside Shell.
 */
final class VideoLayers {
    private static final String TAG = "ombrine-video";
    private static final Rect EMPTY_CLIP = new Rect(0, 0, 0, 0);

    private final Shell shell;
    private FrameLayout container;
    private volatile int surfW, surfH; // volatile: dump() runs on a binder thread
    private volatile List<VideoLayerSpec> specs = Collections.emptyList();
    private final Map<Integer, Entry> entries = new LinkedHashMap<>();

    VideoLayers(Shell shell) { this.shell = shell; }

    private final class Entry implements SurfaceHolder.Callback {
        final int id;
        final SurfaceView view;
        int dstX, dstY, dstW, dstH;
        int clipL, clipT, clipR, clipB;
        boolean visible;
        boolean attached;

        Entry(Context ctx, int id) {
            this.id = id;
            this.view = new SurfaceView(ctx);
            view.setClickable(false);
            view.setFocusable(false);
            view.setFocusableInTouchMode(false);
            if (Build.VERSION.SDK_INT >= 33) {
                view.setSurfaceLifecycle(SurfaceView.SURFACE_LIFECYCLE_FOLLOWS_ATTACHMENT);
            }
            view.getHolder().addCallback(this);
        }

        @Override public void surfaceCreated(SurfaceHolder h) {
            Surface s = h.getSurface();
            if (s != null && s.isValid()) {
                MediaLink.get(shell).setSurface(id, s, false);
            }
        }

        @Override public void surfaceChanged(SurfaceHolder h, int format, int w, int hh) {
            Surface s = h.getSurface();
            if (s != null && s.isValid()) {
                MediaLink.get(shell).setSurface(id, s, false);
            }
        }

        @Override public void surfaceDestroyed(SurfaceHolder h) {
            // Synchronously detach from MediaService before returning so
            // MediaCodec never renders into a destroyed Surface.
            MediaLink.get(shell).setSurface(id, null, true);
        }

        void apply(VideoLayerSpec s) {
            int w = Math.max(1, s.dstWidth());
            int h = Math.max(1, s.dstHeight());
            if (!attached || w != dstW || h != dstH) {
                FrameLayout.LayoutParams lp = new FrameLayout.LayoutParams(w, h);
                view.setLayoutParams(lp);
                dstW = w;
                dstH = h;
            }
            if (!attached || s.dstX0 != dstX) {
                view.setTranslationX(s.dstX0);
                dstX = s.dstX0;
            }
            if (!attached || s.dstY0 != dstY) {
                view.setTranslationY(s.dstY0);
                dstY = s.dstY0;
            }
            boolean vis = s.visible && !s.clipEmpty();
            int cl = vis ? s.clipX0 - s.dstX0 : 0;
            int ct = vis ? s.clipY0 - s.dstY0 : 0;
            int cr = vis ? s.clipX1 - s.dstX0 : 0;
            int cb = vis ? s.clipY1 - s.dstY0 : 0;
            if (!attached || vis != visible || cl != clipL || ct != clipT || cr != clipR || cb != clipB) {
                visible = vis;
                clipL = cl; clipT = ct; clipR = cr; clipB = cb;
                if (!vis || cr <= cl || cb <= ct) {
                    view.setClipBounds(EMPTY_CLIP);
                } else {
                    view.setClipBounds(new Rect(cl, ct, cr, cb));
                }
                if (view.getVisibility() != View.VISIBLE) {
                    view.setVisibility(View.VISIBLE);
                }
            }
            attached = true;
        }

        void destroy(FrameLayout parent) {
            view.getHolder().removeCallback(this);
            // removeView destroys the Surface right away and the callback is
            // gone: detach MediaCodec first, like surfaceDestroyed (bounded)
            MediaLink.get(shell).setSurface(id, null, true);
            if (parent != null) {
                parent.removeView(view);
            }
        }
    }

    /** Attaches a MainActivity's video container (UI thread). */
    void attach(FrameLayout c) {
        if (container == c) return;
        detach(container);
        container = c;
        reconcile();
    }

    /** Detaches when MainActivity is destroyed or switches to fatal screen (UI thread). */
    void detach(FrameLayout c) {
        if (c == null || container != c) return;
        for (Entry e : entries.values()) {
            e.destroy(c);
        }
        entries.clear();
        container = null;
    }

    /** Updates the viewport size (UI thread, from GoView surfaceChanged). */
    void setViewport(int w, int h) {
        surfW = Math.max(0, w);
        surfH = Math.max(0, h);
        reconcile();
    }

    /** Applies a parsed G_VIDEO_LAYERS update from Go (called on socket thread). */
    void update(final List<VideoLayerSpec> next) {
        shell.main.post(new Runnable() { public void run() {
            specs = next;
            reconcile();
        }});
    }

    /** Drops all layers (browser disconnected or exited). */
    void clearAll() {
        shell.main.post(new Runnable() { public void run() {
            specs = Collections.emptyList();
            reconcile();
            MediaLink.get(shell).clearSurfaces();
        }});
    }

    private void reconcile() {
        FrameLayout c = container;
        if (c == null) return;
        Set<Integer> keep = new HashSet<>(specs.size() * 2);
        for (VideoLayerSpec s : specs) keep.add(s.id);

        List<Integer> dead = new ArrayList<>();
        for (Integer id : entries.keySet()) {
            if (!keep.contains(id)) dead.add(id);
        }
        for (Integer id : dead) {
            Entry e = entries.remove(id);
            if (e != null) e.destroy(c);
        }

        // specs are already sorted by (z, id) in VideoLayerSpec.parse.
        int targetIndex = 0;
        for (VideoLayerSpec raw : specs) {
            VideoLayerSpec s = surfW > 0 && surfH > 0 ? raw.clampToViewport(surfW, surfH) : raw;
            Entry e = entries.get(s.id);
            if (e == null) {
                e = new Entry(c.getContext(), s.id);
                entries.put(s.id, e);
                c.addView(e.view, Math.min(targetIndex, c.getChildCount()),
                        new FrameLayout.LayoutParams(Math.max(1, s.dstWidth()), Math.max(1, s.dstHeight())));
            } else {
                int curIdx = c.indexOfChild(e.view);
                if (curIdx != targetIndex && curIdx >= 0) {
                    // Preserve z-order without detaching if already ordered.
                    c.bringChildToFront(e.view);
                }
            }
            e.apply(s);
            targetIndex++;
        }
    }

    void dump(PrintWriter w) {
        w.println("video layers: " + specs.size() + " (viewport " + surfW + "x" + surfH + ")");
        for (VideoLayerSpec s : specs) {
            w.println("  id=" + s.id + " dst=(" + s.dstX0 + "," + s.dstY0 + ")-(" + s.dstX1 + "," + s.dstY1
                    + ") clip=(" + s.clipX0 + "," + s.clipY0 + ")-(" + s.clipX1 + "," + s.clipY1
                    + ") vis=" + s.visible + " z=" + s.z);
        }
    }
}
