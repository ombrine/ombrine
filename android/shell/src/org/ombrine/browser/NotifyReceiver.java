package org.ombrine.browser;

import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;

/** Tells the browser that the user dismissed one of its notifications. */
public final class NotifyReceiver extends BroadcastReceiver {
    @Override
    public void onReceive(Context c, Intent it) {
        int id = it.getIntExtra("notification", 0);
        if (id != 0) Shell.get(c).notificationEvent(id, 2);
    }
}
