package com.reelstudio.ai;

import android.app.Activity;
import android.webkit.JavascriptInterface;

import java.lang.ref.WeakReference;

/**
 * JavaScript bridge exposed to the ReelStudio WebView as `window.Android`.
 * Only used for app-shell actions (in-app update); the web UI checks for
 * its presence and hides Android-only UI on desktop.
 */
public class WebAppBridge {
    private final WeakReference<Activity> ref;

    public WebAppBridge(Activity activity) {
        ref = new WeakReference<>(activity);
    }

    @JavascriptInterface
    public void updateCheck() {
        Activity a = ref.get();
        if (a != null) {
            UpdateChecker.check(a, true);
        }
    }

    @JavascriptInterface
    public String getAppVersion() {
        Activity a = ref.get();
        if (a == null) {
            return "v1.0.0";
        }
        return UpdateChecker.appVersionLabel(a);
    }
}
