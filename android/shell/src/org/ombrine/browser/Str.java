package org.ombrine.browser;

import android.content.Context;

/**
 * The shell's user-visible strings, from res/values*\/strings.xml looked
 * up by name (the build compiles resources with aapt2 but does not
 * generate R.java). The English fallback is used if a name is missing.
 */
final class Str {
    private Str() {}

    static String get(Context c, String name, String fallback, Object... args) {
        String f = fallback;
        if (c != null) {
            int id = c.getResources().getIdentifier(name, "string", c.getPackageName());
            if (id != 0) f = c.getString(id);
        }
        if (args.length == 0) return f;
        try {
            return String.format(f, args);
        } catch (java.util.IllegalFormatException e) {
            return String.format(fallback, args);
        }
    }
}
