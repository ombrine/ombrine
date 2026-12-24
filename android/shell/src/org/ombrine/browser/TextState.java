package org.ombrine.browser;

import android.text.InputType;
import android.view.inputmethod.EditorInfo;

/**
 * The focused editable as the browser describes it (TEXT_INPUT): what
 * kind of keyboard to show, the action key, and the text around the caret
 * so that InputConnection queries can be answered without a round trip.
 * Offsets are UTF-16 units from the start of the editable's value.
 */
final class TextState {
    // kinds (ptypes.TextInputKind)
    static final int NONE = 0, TEXT = 1, URL = 2, EMAIL = 3, NUMBER = 4, DECIMAL = 5, TEL = 6, PASSWORD = 7, SEARCH = 8;
    // flags
    static final int SHOW = 1, MULTILINE = 2, NO_LEARNING = 4, HAS_TEXT = 8;

    int kind, action, flags;
    // the web-form variation of plain text fields, flipped when only the
    // action changes: keyboards keep their layout and action key across a
    // restartInput with the same inputType (GoView.setTextState)
    boolean webVariation;
    int x0, y0, x1, y1;
    int selStart, selEnd, compStart = -1, compEnd = -1, textStart;
    String text = "";

    static TextState read(Wire.Dec d) {
        TextState s = new TextState();
        s.kind = d.u32();
        s.action = d.u32();
        s.flags = d.u32();
        s.x0 = d.u32(); s.y0 = d.u32(); s.x1 = d.u32(); s.y1 = d.u32();
        s.selStart = d.u32(); s.selEnd = d.u32();
        s.compStart = d.u32(); s.compEnd = d.u32();
        s.textStart = d.u32();
        s.text = d.str(64 << 10);
        if (s.kind < NONE || s.kind > SEARCH) s.kind = TEXT;
        if (s.textStart < 0) s.textStart = 0;
        if (s.selStart < 0 || s.selEnd < s.selStart) s.selStart = s.selEnd = Math.max(0, s.selEnd);
        return s;
    }

    boolean hasText() { return (flags & HAS_TEXT) != 0; }

    /** Same keyboard configuration (no restartInput needed). */
    boolean sameEditor(TextState o) {
        return o != null && o.kind == kind && o.action == action && (o.flags & ~(SHOW | HAS_TEXT)) == (flags & ~(SHOW | HAS_TEXT));
    }

    /** Text before the caret, at most n chars of what we know. */
    String before(int n) {
        if (n <= 0) return "";
        int caret = clamp(selStart - textStart);
        return text.substring(caret - Math.min(caret, n), caret);
    }

    String after(int n) {
        if (n <= 0) return "";
        int caret = clamp(selEnd - textStart);
        return text.substring(caret, caret + Math.min(text.length() - caret, n));
    }

    String selected() {
        return text.substring(clamp(selStart - textStart), clamp(selEnd - textStart));
    }

    private int clamp(int i) { return Math.max(0, Math.min(text.length(), i)); }

    void fill(EditorInfo info) {
        int t;
        switch (kind) {
            case URL: t = InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI; break;
            case EMAIL: t = InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_EMAIL_ADDRESS; break;
            case NUMBER: t = InputType.TYPE_CLASS_NUMBER; break;
            case DECIMAL: t = InputType.TYPE_CLASS_NUMBER | InputType.TYPE_NUMBER_FLAG_DECIMAL | InputType.TYPE_NUMBER_FLAG_SIGNED; break;
            case TEL: t = InputType.TYPE_CLASS_PHONE; break;
            case PASSWORD: t = InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_WEB_PASSWORD; break;
            default:
                t = InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_FLAG_AUTO_CORRECT;
                if (webVariation) t |= InputType.TYPE_TEXT_VARIATION_WEB_EDIT_TEXT;
                if ((flags & MULTILINE) != 0) t |= InputType.TYPE_TEXT_FLAG_MULTI_LINE | InputType.TYPE_TEXT_FLAG_CAP_SENTENCES;
        }
        info.inputType = t;
        int opts = EditorInfo.IME_FLAG_NO_FULLSCREEN | EditorInfo.IME_FLAG_NO_EXTRACT_UI;
        switch (action) {
            case 1: opts |= EditorInfo.IME_ACTION_GO; break;
            case 2: opts |= EditorInfo.IME_ACTION_SEARCH; break;
            case 3: opts |= EditorInfo.IME_ACTION_SEND; break;
            case 4: opts |= EditorInfo.IME_ACTION_NEXT; break;
            case 5: opts |= EditorInfo.IME_ACTION_PREVIOUS; break;
            case 6: opts |= EditorInfo.IME_ACTION_DONE; break;
            default:
                opts |= (flags & MULTILINE) != 0 ? EditorInfo.IME_FLAG_NO_ENTER_ACTION | EditorInfo.IME_ACTION_NONE
                        : kind == URL ? EditorInfo.IME_ACTION_GO : EditorInfo.IME_ACTION_DONE;
        }
        if ((flags & NO_LEARNING) != 0 || kind == PASSWORD) opts |= EditorInfo.IME_FLAG_NO_PERSONALIZED_LEARNING;
        info.imeOptions = opts;
        if (hasText()) {
            info.initialSelStart = selStart;
            info.initialSelEnd = selEnd;
        } else {
            info.initialSelStart = info.initialSelEnd = -1;
        }
    }
}
