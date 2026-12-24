package org.ombrine.browser;

import android.content.Context;
import android.util.Log;
import android.view.KeyEvent;
import android.view.MotionEvent;
import android.view.SurfaceView;
import android.view.inputmethod.BaseInputConnection;
import android.view.inputmethod.EditorInfo;
import android.view.inputmethod.ExtractedText;
import android.view.inputmethod.ExtractedTextRequest;
import android.view.inputmethod.InputConnection;
import android.view.inputmethod.InputMethodManager;

import java.nio.charset.StandardCharsets;

/**
 * The browser's surface. It forwards touch, keys and soft-keyboard input
 * to the Go browser and shows or hides the keyboard when the browser says
 * an editable gained or lost focus (TEXT_INPUT).
 */
final class GoView extends SurfaceView {
    private final Shell shell;
    private TextState state; // the focused editable, null when none

    GoView(Context c, Shell shell) {
        super(c);
        this.shell = shell;
        setFocusable(true);
        setFocusableInTouchMode(true);
    }

    // ---- touch -------------------------------------------------------------

    @Override
    public boolean onTouchEvent(MotionEvent e) {
        sendMotion(e, e.getActionMasked());
        return true;
    }

    @Override
    public boolean onGenericMotionEvent(MotionEvent e) {
        // a mouse hovering (Chromebook): a move without buttons
        if (e.getActionMasked() == MotionEvent.ACTION_HOVER_MOVE) {
            sendMotion(e, MotionEvent.ACTION_MOVE);
            return true;
        }
        return super.onGenericMotionEvent(e);
    }

    private void sendMotion(MotionEvent e, int action) {
        switch (action) {
            case MotionEvent.ACTION_DOWN: case MotionEvent.ACTION_UP: case MotionEvent.ACTION_MOVE:
            case MotionEvent.ACTION_CANCEL: case MotionEvent.ACTION_POINTER_DOWN: case MotionEvent.ACTION_POINTER_UP:
                break;
            default:
                return;
        }
        int n = Math.min(e.getPointerCount(), 10);
        int seq = shell.nextSeq();
        shell.presenter.recordInput(seq, e.getEventTime());
        Wire.Enc w = new Wire.Enc().u32(action).u32(Math.min(e.getActionIndex(), n - 1))
                .u32((int) e.getEventTime()).u32(seq).u32(e.getMetaState()).u32(n);
        for (int i = 0; i < n; i++) {
            w.u32(e.getPointerId(i)).f32(e.getX(i)).f32(e.getY(i)).f32(e.getPressure(i))
                    .f32(e.getTouchMajor(i)).u32(e.getToolType(i));
        }
        shell.send(Wire.S_TOUCH, w.done());
    }

    // ---- keys --------------------------------------------------------------

    private boolean key(KeyEvent e, boolean down) {
        switch (e.getKeyCode()) {
            case KeyEvent.KEYCODE_BACK: case KeyEvent.KEYCODE_VOLUME_UP: case KeyEvent.KEYCODE_VOLUME_DOWN:
            case KeyEvent.KEYCODE_VOLUME_MUTE: case KeyEvent.KEYCODE_POWER: case KeyEvent.KEYCODE_CAMERA:
            case KeyEvent.KEYCODE_HOME: case KeyEvent.KEYCODE_APP_SWITCH:
                return false; // the system's
        }
        int seq = shell.nextSeq();
        shell.presenter.recordInput(seq, e.getEventTime());
        // the character with only Shift/Caps Lock applied, so that Ctrl
        // shortcuts carry their letter
        int uni = e.getUnicodeChar(e.getMetaState() & (KeyEvent.META_SHIFT_MASK | KeyEvent.META_CAPS_LOCK_ON));
        shell.send(Wire.S_KEY, new Wire.Enc().u32(down ? 1 : 0).u32(e.getKeyCode()).u32(e.getScanCode())
                .u32(uni).u32(e.getMetaState()).u32(e.getRepeatCount()).u32(seq).done());
        return true;
    }

    @Override public boolean onKeyDown(int k, KeyEvent e) { return key(e, true) || super.onKeyDown(k, e); }
    @Override public boolean onKeyUp(int k, KeyEvent e) { return key(e, false) || super.onKeyUp(k, e); }

    @Override
    public boolean onKeyMultiple(int k, int count, KeyEvent e) {
        if (k == KeyEvent.KEYCODE_UNKNOWN && e.getCharacters() != null) {
            commit(e.getCharacters(), 1);
            return true;
        }
        return super.onKeyMultiple(k, count, e);
    }

    // ---- soft keyboard -----------------------------------------------------

    private InputMethodManager imm() {
        return (InputMethodManager) getContext().getSystemService(Context.INPUT_METHOD_SERVICE);
    }

    /** Applies a TEXT_INPUT from the browser (UI thread). */
    void setTextState(TextState s) {
        TextState old = state;
        if (s.kind == TextState.NONE) {
            state = null;
            if (old != null) {
                imm().hideSoftInputFromWindow(getWindowToken(), 0);
                imm().restartInput(this);
            }
            return;
        }
        state = s;
        if (old != null) s.webVariation = old.webVariation;
        if (!s.sameEditor(old)) {
            if (old != null && old.kind == s.kind && old.action != s.action
                    && ((old.flags ^ s.flags) & ~(TextState.SHOW | TextState.HAS_TEXT)) == 0) s.webVariation = !old.webVariation; // only the action changed
            imm().restartInput(this); // new EditorInfo (keyboard type, action)
        } else if (s.hasText()) {
            imm().updateSelection(this, s.selStart, s.selEnd, s.compStart, s.compEnd);
        }
        if ((s.flags & TextState.SHOW) != 0) {
            requestFocus();
            imm().showSoftInput(this, 0);
        }
    }

    @Override public boolean onCheckIsTextEditor() { return state != null; }

    private void commit(CharSequence t, int cursor) {
        shell.send(Wire.S_COMMIT, new Wire.Enc().u32(cursor).str(t.toString()).done());
    }

    @Override
    public InputConnection onCreateInputConnection(EditorInfo info) {
        TextState s = state;
        if (s == null) {
            info.inputType = android.text.InputType.TYPE_NULL;
            return null;
        }
        s.fill(info);
        return new Connection(this);
    }

    /**
     * The keyboard's view of the editable. Edits go to the browser, which
     * applies them to the page and sends the new state back; queries are
     * answered from the last state it sent.
     */
    private final class Connection extends BaseInputConnection {
        Connection(GoView v) { super(v, false); }

        @Override public boolean commitText(CharSequence t, int pos) { commit(t, pos); return true; }

        @Override
        public boolean setComposingText(CharSequence t, int pos) {
            shell.send(Wire.S_COMPOSE, new Wire.Enc().u32(pos).str(t.toString()).done());
            return true;
        }

        @Override public boolean finishComposingText() { shell.send(Wire.S_FINISH, new byte[0]); return true; }

        @Override
        public boolean deleteSurroundingText(int before, int after) {
            shell.send(Wire.S_DELETE, new Wire.Enc().u32(before).u32(after).done());
            return true;
        }

        @Override
        public boolean setSelection(int start, int end) {
            shell.send(Wire.S_SELECT, new Wire.Enc().u32(start).u32(end).done());
            return true;
        }

        @Override
        public boolean setComposingRegion(int start, int end) {
            shell.send(Wire.S_REGION, new Wire.Enc().u32(start).u32(end).done());
            return true;
        }

        @Override
        public boolean performEditorAction(int action) {
            shell.send(Wire.S_ACTION, new Wire.Enc().u32(action).done());
            switch (action) { // the input is done: close the keyboard, as other browsers do
                case EditorInfo.IME_ACTION_GO:
                case EditorInfo.IME_ACTION_SEARCH:
                case EditorInfo.IME_ACTION_SEND:
                case EditorInfo.IME_ACTION_DONE:
                    imm().hideSoftInputFromWindow(getWindowToken(), 0);
            }
            return true;
        }

        @Override
        public boolean sendKeyEvent(KeyEvent e) {
            if (e.getAction() == KeyEvent.ACTION_DOWN) return key(e, true);
            if (e.getAction() == KeyEvent.ACTION_UP) return key(e, false);
            return super.sendKeyEvent(e);
        }

        @Override public CharSequence getTextBeforeCursor(int n, int flags) { TextState s = state; return s == null ? "" : s.before(n); }
        @Override public CharSequence getTextAfterCursor(int n, int flags) { TextState s = state; return s == null ? "" : s.after(n); }
        @Override public CharSequence getSelectedText(int flags) { TextState s = state; return s == null ? null : s.selected(); }
        @Override public ExtractedText getExtractedText(ExtractedTextRequest r, int flags) { return null; }

        @Override
        public int getCursorCapsMode(int reqModes) {
            TextState s = state;
            if (s == null || !s.hasText()) return 0;
            return android.text.TextUtils.getCapsMode(s.before(64), s.before(64).length(), reqModes);
        }
    }

    static byte[] utf8(String s) { return s.getBytes(StandardCharsets.UTF_8); }
}
