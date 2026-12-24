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
 * opened with ACTION_VIEW): read-only, only shares in cache/open
 * (content://…/open/&lt;id&gt;/&lt;name&gt;, one fresh id per share: Shares), and
 * only to apps granted the URI (the provider is not exported). A minimal
 * stand-in for AndroidX's FileProvider.
 */
public final class FilesProvider extends ContentProvider {
    static final String AUTHORITY = "org.ombrine.browser.files";
    static final String DIR = "open";

    /** The URI of share id's file name. */
    static Uri uriFor(String id, String name) {
        return new Uri.Builder().scheme("content").authority(AUTHORITY).appendPath(DIR).appendPath(id).appendPath(name).build();
    }

    /** The URI of a file of the old layout (open/<name>), only to revoke its grants. */
    static Uri legacyUriFor(String name) {
        return new Uri.Builder().scheme("content").authority(AUTHORITY).appendPath(DIR).appendPath(name).build();
    }

    static String safeName(String s) { return Shares.safeName(s); }

    private File fileOf(Uri uri) throws FileNotFoundException {
        java.util.List<String> p = uri.getPathSegments();
        if (p.size() != 3 || !DIR.equals(p.get(0))) throw new FileNotFoundException();
        File f = Shares.resolve(new File(getContext().getCacheDir(), DIR), p.get(1), p.get(2));
        if (f == null) throw new FileNotFoundException();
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
