package org.ombrine.browser;

import java.io.ByteArrayInputStream;
import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.ArrayList;
import java.util.List;

/**
 * Host test of Shares (security re-audit AND-1), no Android or JUnit
 * needed (android/README.md):
 *
 *   javac -d OUT android/shell/src/org/ombrine/browser/Shares.java android/shell/test/org/ombrine/browser/SharesTest.java
 *   java -cp OUT org.ombrine.browser.SharesTest
 */
public final class SharesTest {
    private static int failures;

    private static void check(boolean ok, String what) {
        if (!ok) {
            failures++;
            System.out.println("FAIL: " + what);
        }
    }

    private static String read(File f) throws IOException {
        return new String(Files.readAllBytes(f.toPath()), StandardCharsets.UTF_8);
    }

    private static InputStream bytes(String s) { return new ByteArrayInputStream(s.getBytes(StandardCharsets.UTF_8)); }

    public static void main(String[] args) throws Exception {
        File root = Files.createTempDirectory("shares-test").toFile();
        File open = new File(root, "open");

        // two shares of the same name: distinct ids and files, the first unchanged
        Shares.Share a = Shares.create(open, "report.pdf", bytes("first"));
        Shares.Share b = Shares.create(open, "report.pdf", bytes("second"));
        check(!a.id.equals(b.id), "same id for two shares");
        check(Shares.validId(a.id) && Shares.validId(b.id), "invalid generated id " + a.id);
        check(a.name.equals("report.pdf") && b.name.equals("report.pdf"), "names " + a.name + " " + b.name);
        File fa = Shares.resolve(open, a.id, a.name), fb = Shares.resolve(open, b.id, b.name);
        check(fa != null && read(fa).equals("first"), "the first share no longer holds its own file");
        check(fb != null && read(fb).equals("second"), "the second share's file");
        check(!a.file.canWrite(), "a share's file stays writable");

        // malformed URI parts resolve to nothing
        check(Shares.resolve(open, "..", "report.pdf") == null, "id ..");
        check(Shares.resolve(open, a.id.toUpperCase(), a.name) == null, "uppercase id");
        check(Shares.resolve(open, a.id.substring(1), a.name) == null, "short id");
        check(Shares.resolve(open, a.id, "../" + a.name) == null, "name with a separator");
        check(Shares.resolve(open, a.id, ".hidden") == null, "name with a leading dot");
        check(Shares.resolve(open, a.id, "other.pdf") == null, "a name the share does not hold");
        check(Shares.safeName("a/b\\c:d\u0001").equals("a_b_c_d_"), "safeName " + Shares.safeName("a/b\\c:d\u0001"));
        check(Shares.safeName("..").equals("file") && Shares.safeName(null).equals("file"), "safeName of dots or null");

        // a failed copy leaves nothing behind
        int before = open.list().length;
        try {
            Shares.create(open, "broken.bin", new InputStream() {
                int n;
                @Override public int read() throws IOException { return read(new byte[1], 0, 1); }
                @Override public int read(byte[] buf, int off, int len) throws IOException {
                    if (n++ > 0) throw new IOException("boom");
                    buf[off] = 'x';
                    return 1;
                }
            });
            check(false, "a failing stream made a share");
        } catch (IOException e) {
            // expected
        }
        check(open.list().length == before, "a failed copy left a directory");

        // expiry: old shares and old-layout files are revoked and deleted
        File legacy = new File(open, "report.pdf"); // the old layout: open/<name>
        Files.write(legacy.toPath(), "legacy".getBytes(StandardCharsets.UTF_8));
        long now = System.currentTimeMillis();
        new File(open, a.id).setLastModified(now - 2 * Shares.MAX_AGE_MS);
        final List<String> revoked = new ArrayList<>();
        Shares.Revoker rv = new Shares.Revoker() {
            public void revoke(String id, String name) { revoked.add(id + "/" + name); }
        };
        int n = Shares.expire(open, now, Shares.MAX_AGE_MS, Shares.MAX_SHARES, rv);
        check(n == 2, "expired " + n + " entries, want 2");
        check(revoked.contains(a.id + "/report.pdf"), "the old share's grant was not revoked: " + revoked);
        check(revoked.contains("null/report.pdf"), "the old-layout file's grant was not revoked: " + revoked);
        check(!new File(open, a.id).exists() && !legacy.exists(), "expired entries still on disk");
        check(Shares.resolve(open, b.id, b.name) != null, "a fresh share was expired");

        // the count bound keeps the newest
        List<Shares.Share> many = new ArrayList<>();
        for (int i = 0; i < 5; i++) {
            Shares.Share s = Shares.create(open, "f" + i, bytes("x"));
            new File(open, s.id).setLastModified(now - 1000L * (10 - i)); // f4 newest
            many.add(s);
        }
        new File(open, b.id).setLastModified(now - 100000);
        revoked.clear();
        Shares.expire(open, now, Shares.MAX_AGE_MS, 2, rv);
        check(Shares.resolve(open, many.get(4).id, "f4") != null && Shares.resolve(open, many.get(3).id, "f3") != null, "newest shares removed");
        check(open.list().length == 2, "kept " + open.list().length + " shares, want 2");
        check(revoked.size() == 4, "revoked " + revoked);

        // keep 0 empties the directory (and the test leaves nothing behind)
        Shares.expire(open, now, Shares.MAX_AGE_MS, 0, null);
        check(open.list().length == 0, "keep 0 left " + open.list().length + " entries");
        open.delete();
        root.delete();

        if (failures > 0) {
            System.out.println(failures + " failure(s)");
            System.exit(1);
        }
        System.out.println("ok SharesTest");
    }
}
