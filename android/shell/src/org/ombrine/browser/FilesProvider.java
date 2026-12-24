package org.ombrine.browser;

import android.content.ContentProvider;
import android.content.ContentValues;
import android.database.Cursor;
import android.database.MatrixCursor;
import android.net.Uri;
import android.os.ParcelFileDescriptor;
import android.provider.OpenableColumns;
import android.webkit.MimeTypeMap;

import java.io.File;
import java.io.FileNotFoundException;
import java.util.Locale;

/**
 * Serves the files the browser hands to other apps (a finished download
 * opened with ACTION_VIEW): read-only, only from cache/open, and only to
 * apps granted the URI (the provider is not exported). A minimal stand-in
 * for AndroidX's FileProvider.
 */
public final class FilesProvider extends ContentProvider {
    static final String AUTHORITY = "org.ombrine.browser.files";
    static final String DIR = "open";

    static Uri uriFor(String name) {
        return new Uri.Builder().scheme("content").authority(AUTHORITY).appendPath(DIR).appendPath(name).build();
    }

    /** A plain file name: no separators, no leading dots, bounded. */
    static String safeName(String s) {
        StringBuilder b = new StringBuilder();
        for (int i = 0; i < s.length() && b.length() < 200; i++) {
            char c = s.charAt(i);
            b.append(c < 0x20 || c == '/' || c == '\\' || c == ':' || c == 0x7f ? '_' : c);
        }
        String r = b.toString().trim();
        while (r.startsWith(".")) r = r.substring(1);
        return r.isEmpty() ? "file" : r;
    }

    private File fileOf(Uri uri) throws FileNotFoundException {
        if (uri.getPathSegments().size() != 2 || !DIR.equals(uri.getPathSegments().get(0))) throw new FileNotFoundException();
        String name = uri.getPathSegments().get(1);
        if (!name.equals(safeName(name))) throw new FileNotFoundException();
        File f = new File(new File(getContext().getCacheDir(), DIR), name);
        if (!f.isFile()) throw new FileNotFoundException();
        return f;
    }

    @Override public boolean onCreate() { return true; }

    @Override
    public ParcelFileDescriptor openFile(Uri uri, String mode) throws FileNotFoundException {
        if (!"r".equals(mode)) throw new SecurityException("read-only");
        return ParcelFileDescriptor.open(fileOf(uri), ParcelFileDescriptor.MODE_READ_ONLY);
    }

    @Override
    public Cursor query(Uri uri, String[] projection, String sel, String[] args, String sort) {
        File f;
        try { f = fileOf(uri); } catch (FileNotFoundException e) { return null; }
        MatrixCursor c = new MatrixCursor(new String[]{OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE});
        c.addRow(new Object[]{f.getName(), f.length()});
        return c;
    }

    @Override
    public String getType(Uri uri) {
        String n = uri.getLastPathSegment();
        int dot = n == null ? -1 : n.lastIndexOf('.');
        String t = dot < 0 ? null : MimeTypeMap.getSingleton().getMimeTypeFromExtension(n.substring(dot + 1).toLowerCase(Locale.ROOT));
        return t == null ? "application/octet-stream" : t;
    }

    @Override public Uri insert(Uri uri, ContentValues v) { throw new UnsupportedOperationException(); }
    @Override public int delete(Uri uri, String s, String[] a) { throw new UnsupportedOperationException(); }
    @Override public int update(Uri uri, ContentValues v, String s, String[] a) { throw new UnsupportedOperationException(); }
}
