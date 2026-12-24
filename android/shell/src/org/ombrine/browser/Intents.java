package org.ombrine.browser;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.util.Arrays;
import java.util.HashSet;
import java.util.Locale;
import java.util.Set;

/**
 * Pure-Java validation helpers for untrusted Android Intents, notification
 * tokens, and file-open MIME/extension checks. No Android classes here so
 * host JDK unit tests exercise every rule directly.
 */
final class Intents {
    private Intents() {}

    static final int MAX_URL_LEN = 4096;
    static final int MAX_TEXT_LEN = 4096;
    static final int MAX_DISPLAY_NAME = 512;

    private static final Set<String> BLOCKED_EXTS = new HashSet<>(Arrays.asList(
            "apk", "aab", "xapk", "apks", "dex", "odex", "vdex", "so", "jar"
    ));

    private static final Set<String> BLOCKED_MIMES = new HashSet<>(Arrays.asList(
            "application/vnd.android.package-archive",
            "application/java-archive",
            "application/x-dex"
    ));

    /**
     * Validates an external VIEW intent URL: absolute http:// or https://,
     * bounded length, no whitespace or ASCII control characters, non-empty
     * host, no credentials (or bare "@") or backslashes in the authority, and
     * a valid optional port. Returns the validated string, or null.
     */
    static String validWebURL(String s) {
        if (s == null || s.isEmpty() || s.length() > MAX_URL_LEN) return null;
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            if (c <= 0x20 || c == 0x7f) return null;
        }
        String low = s.toLowerCase(Locale.ROOT);
        int authStart;
        if (low.startsWith("http://")) authStart = 7;
        else if (low.startsWith("https://")) authStart = 8;
        else return null;

        int authEnd = s.length();
        for (int i = authStart; i < s.length(); i++) {
            char c = s.charAt(i);
            if (c == '/' || c == '?' || c == '#') {
                authEnd = i;
                break;
            }
        }
        if (authEnd <= authStart) return null;
        String auth = s.substring(authStart, authEnd);
        if (auth.indexOf('@') >= 0 || auth.indexOf('\\') >= 0) return null;

        String host;
        String portStr = null;
        if (auth.charAt(0) == '[') {
            int close = auth.indexOf(']');
            if (close <= 1) return null;
            host = auth.substring(1, close);
            if (close + 1 < auth.length()) {
                if (auth.charAt(close + 1) != ':') return null;
                portStr = auth.substring(close + 2);
            }
        } else {
            int colon = auth.indexOf(':');
            if (colon >= 0) {
                if (auth.indexOf(':', colon + 1) >= 0) return null;
                host = auth.substring(0, colon);
                portStr = auth.substring(colon + 1);
            } else {
                host = auth;
            }
        }
        if (host.isEmpty()) return null;
        if (portStr != null) {
            if (portStr.isEmpty() || portStr.length() > 5) return null;
            int port = 0;
            for (int i = 0; i < portStr.length(); i++) {
                char c = portStr.charAt(i);
                if (c < '0' || c > '9') return null;
                port = port * 10 + (c - '0');
            }
            if (port > 65535) return null;
        }
        return s;
    }

    /** Clips s to at most maxChars UTF-16 code units without splitting a surrogate pair. */
    static String clipText(String s, int maxChars) {
        if (s == null || maxChars <= 0) return "";
        if (s.length() <= maxChars) return s;
        int n = maxChars;
        if (n > 0 && Character.isHighSurrogate(s.charAt(n - 1))) n--;
        return s.substring(0, n);
    }

    /** Constant-time check of the shell's per-process notification click token. */
    static boolean validNotifyToken(String expected, String got) {
        if (expected == null || expected.isEmpty() || got == null || got.isEmpty()) return false;
        return MessageDigest.isEqual(
                expected.getBytes(StandardCharsets.US_ASCII),
                got.getBytes(StandardCharsets.US_ASCII));
    }

    /**
     * Whether a MIME type or file name must not be opened with ACTION_VIEW:
     * rejects Android package/executable types, wildcards, and malformed MIME
     * strings.
     */
    static boolean blockedOpenType(String mime, String name) {
        if (name != null) {
            String safe = Shares.safeName(name);
            int dot = safe.lastIndexOf('.');
            if (dot >= 0 && dot + 1 < safe.length()) {
                String ext = safe.substring(dot + 1).toLowerCase(Locale.ROOT);
                if (BLOCKED_EXTS.contains(ext)) return true;
            }
        }
        if (mime == null || mime.isEmpty() || mime.length() > 128) return true;
        int slash = mime.indexOf('/');
        if (slash <= 0 || slash >= mime.length() - 1 || mime.indexOf('/', slash + 1) >= 0) return true;
        if (mime.indexOf('*') >= 0) return true;
        for (int i = 0; i < mime.length(); i++) {
            char c = mime.charAt(i);
            if (c <= 0x20 || c == 0x7f || c == ';') return true;
        }
        return BLOCKED_MIMES.contains(mime.toLowerCase(Locale.ROOT));
    }
}
