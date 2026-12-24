package org.ombrine.browser;

import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.nio.file.Files;
import java.nio.file.StandardOpenOption;
import java.security.SecureRandom;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.Comparator;
import java.util.List;

/**
 * The files the browser hands to other apps (FilesProvider; a finished
 * download opened with ACTION_VIEW), kept in cache/open.
 *
 * Each share gets a fresh directory named by a random id, created for it
 * alone, holding one new file under the shared name:
 * cache/open/&lt;id&gt;/&lt;name&gt;, served as content://…/open/&lt;id&gt;/&lt;name&gt;. A file
 * is never overwritten or reused, so a grant an app received for one share
 * never reaches a later share with the same name (security re-audit
 * AND-1). Old shares expire: before each new share and when the app
 * starts, shares older than MAX_AGE_MS or beyond the newest MAX_SHARES are
 * revoked (the caller's Revoker, revokeUriPermission) and then deleted, as
 * is anything else in the directory (files of the old, name-only layout).
 *
 * No Android classes here, so that a plain JVM can test it
 * (android/shell/test).
 */
final class Shares {
    static final long MAX_AGE_MS = 60L * 60 * 1000; // a viewer may reopen the URI for a while
    static final int MAX_SHARES = 16;
    static final long MAX_BYTES = 4L << 30;
    static final int ID_HEX = 32; // 128 random bits
    private static final int MAX_ENTRIES = 4096; // bound on the directory walk

    /** Revokes the URI grants of a share (id null: a file of the old layout, named name). */
    interface Revoker { void revoke(String id, String name); }

    static final class Share {
        final String id, name;
        final File file;
        Share(String id, String name, File file) { this.id = id; this.name = name; this.file = file; }
    }

    private static final SecureRandom RNG = new SecureRandom();

    /** A plain file name: no separators or control characters, no leading dots, bounded. */
    static String safeName(String s) {
        StringBuilder b = new StringBuilder();
        for (int i = 0; s != null && i < s.length() && b.length() < 200; i++) {
            char c = s.charAt(i);
            b.append(c < 0x20 || c == '/' || c == '\\' || c == ':' || c == 0x7f ? '_' : c);
        }
        String r = b.toString().trim();
        while (r.startsWith(".")) r = r.substring(1);
        return r.isEmpty() ? "file" : r;
    }

    /** Whether s is a share id: ID_HEX lowercase hex digits. */
    static boolean validId(String s) {
        if (s == null || s.length() != ID_HEX) return false;
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            if (!(c >= '0' && c <= '9' || c >= 'a' && c <= 'f')) return false;
        }
        return true;
    }

    static String newId() {
        byte[] b = new byte[ID_HEX / 2];
        RNG.nextBytes(b);
        StringBuilder sb = new StringBuilder(ID_HEX);
        for (byte x : b) {
            sb.append(Character.forDigit((x >> 4) & 0xf, 16)).append(Character.forDigit(x & 0xf, 16));
        }
        return sb.toString();
    }

    /**
     * Creates a share of the bytes of in under name: a new directory (never
     * an existing one) and a new file in it (CREATE_NEW), at most MAX_BYTES.
     * On failure nothing is left behind.
     */
    static Share create(File root, String name, InputStream in) throws IOException {
        if (!root.isDirectory() && !root.mkdirs()) throw new IOException("cannot create " + root);
        String safe = safeName(name);
        File dir = null;
        String id = null;
        for (int i = 0; i < 8 && dir == null; i++) {
            id = newId();
            File d = new File(root, id);
            if (d.mkdir()) dir = d; // fails if it exists: a directory is never shared twice
        }
        if (dir == null) throw new IOException("no fresh share directory");
        File f = new File(dir, safe);
        try (OutputStream o = Files.newOutputStream(f.toPath(), StandardOpenOption.CREATE_NEW, StandardOpenOption.WRITE)) {
            byte[] b = new byte[1 << 16];
            long total = 0;
            for (int n; (n = in.read(b)) > 0; ) {
                total += n;
                if (total > MAX_BYTES) throw new IOException("file too large");
                o.write(b, 0, n);
            }
        } catch (IOException | RuntimeException e) {
            f.delete();
            dir.delete();
            throw e;
        }
        f.setReadOnly();
        return new Share(id, safe, f);
    }

    /** The file of share id named name, or null when there is none (or the parts are malformed). */
    static File resolve(File root, String id, String name) {
        if (!validId(id) || name == null || !name.equals(safeName(name))) return null;
        File f = new File(new File(root, id), name);
        return f.isFile() ? f : null;
    }

    /**
     * Revokes and deletes the shares older than maxAge at now, and the
     * oldest beyond the newest keep, plus anything in root that is not a
     * share directory. Returns the number of entries removed.
     */
    static int expire(File root, long now, long maxAge, int keep, Revoker rv) {
        File[] all = root.listFiles();
        if (all == null) return 0;
        if (all.length > MAX_ENTRIES) all = Arrays.copyOf(all, MAX_ENTRIES);
        List<File> shares = new ArrayList<>();
        int removed = 0;
        for (File e : all) {
            if (e.isDirectory() && validId(e.getName())) {
                shares.add(e);
                continue;
            }
            revokeQuietly(rv, null, e.getName()); // the old layout: open/<name>
            removeTree(e, 2);
            removed++;
        }
        final long[] mtime = new long[shares.size()];
        for (int i = 0; i < mtime.length; i++) mtime[i] = shares.get(i).lastModified();
        List<Integer> order = new ArrayList<>();
        for (int i = 0; i < mtime.length; i++) order.add(i);
        Collections.sort(order, new Comparator<Integer>() {
            public int compare(Integer a, Integer b) { return Long.compare(mtime[b], mtime[a]); } // newest first
        });
        for (int k = 0; k < order.size(); k++) {
            int i = order.get(k);
            if (k < keep && now - mtime[i] <= maxAge && mtime[i] <= now + maxAge) continue;
            File d = shares.get(i);
            String[] names = d.list();
            if (names != null) {
                for (int j = 0; j < names.length && j < 64; j++) revokeQuietly(rv, d.getName(), names[j]);
            }
            removeTree(d, 1);
            removed++;
        }
        return removed;
    }

    private static void revokeQuietly(Revoker rv, String id, String name) {
        if (rv == null) return;
        try {
            rv.revoke(id, name);
        } catch (RuntimeException e) {
            // a grant that cannot be revoked still loses its file below
        }
    }

    /** Deletes f, and its entries down to depth levels (bounded). */
    private static void removeTree(File f, int depth) {
        if (depth > 0 && f.isDirectory()) {
            File[] in = f.listFiles();
            if (in != null) {
                for (int i = 0; i < in.length && i < MAX_ENTRIES; i++) removeTree(in[i], depth - 1);
            }
        }
        f.delete();
    }
}
