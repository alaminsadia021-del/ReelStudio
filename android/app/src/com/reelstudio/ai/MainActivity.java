package com.reelstudio.ai;

import android.Manifest;
import android.app.Activity;
import android.content.ContentValues;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Environment;
import android.os.Handler;
import android.os.Looper;
import android.provider.MediaStore;
import android.util.Log;
import android.webkit.CookieManager;
import android.webkit.DownloadListener;
import android.webkit.URLUtil;
import android.webkit.ValueCallback;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceRequest;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.Toast;

import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;

public class MainActivity extends Activity {
    private static final String TAG = "ReelStudio";
    private static final String APP_URL = "http://127.0.0.1:8770/";
    private static final int FILE_CHOOSER_REQ = 2001;

    private WebView webView;
    private ValueCallback<Uri[]> fileCallback;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        if (Build.VERSION.SDK_INT >= 33
                && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS}, 3001);
        }
        Intent svc = new Intent(this, ServerService.class);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            startForegroundService(svc);
        } else {
            startService(svc);
        }

        webView = new WebView(this);
        setContentView(webView);
        WebSettings s = webView.getSettings();
        s.setJavaScriptEnabled(true);
        webView.addJavascriptInterface(new WebAppBridge(this), "Android");
        // In-app self-update: silent check a few seconds after launch
        // (only shows a dialog when a newer build actually exists).
        new Handler(Looper.getMainLooper()).postDelayed(
                () -> UpdateChecker.check(MainActivity.this, false), 4000);
        s.setDomStorageEnabled(true);
        s.setMediaPlaybackRequiresUserGesture(false);
        s.setAllowFileAccess(true);
        s.setUseWideViewPort(true);
        s.setLoadWithOverviewMode(false);
        s.setTextZoom(100);
        s.setUseWideViewPort(true);
        // The app shell is served from localhost: never serve it from the
        // WebView cache. A stale cached index.html (old bottom nav) kept
        // showing after APK updates because the page had no cache headers.
        s.setCacheMode(WebSettings.LOAD_NO_CACHE);
        // Belt and braces: when the APK version changes, drop any cached
        // page from the previous build so the new shell can never be stale.
        int vc = appVersionCode();
        SharedPreferences prefs = getSharedPreferences("rs_prefs", MODE_PRIVATE);
        if (prefs.getInt("lastVC", -1) != vc) {
            webView.clearCache(true);
            prefs.edit().putInt("lastVC", vc).apply();
        }
        CookieManager.getInstance().setAcceptCookie(true);

        webView.setWebViewClient(new WebViewClient() {
            @Override
            public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest req) {
                String url = req.getUrl().toString();
                if (url.startsWith("http://127.0.0.1") || url.startsWith("http://localhost")) {
                    return false;
                }
                try {
                    startActivity(new Intent(Intent.ACTION_VIEW, Uri.parse(url)));
                } catch (Exception e) {
                    Log.w(TAG, "external link failed", e);
                }
                return true;
            }
        });
        webView.setWebChromeClient(new WebChromeClient() {
            @Override
            public boolean onShowFileChooser(WebView view, ValueCallback<Uri[]> callback,
                                             FileChooserParams params) {
                if (fileCallback != null) {
                    fileCallback.onReceiveValue(null);
                }
                fileCallback = callback;
                Intent intent = new Intent(Intent.ACTION_GET_CONTENT);
                intent.addCategory(Intent.CATEGORY_OPENABLE);
                String[] types = params.getAcceptTypes();
                String type = "*/*";
                if (types != null && types.length > 0 && types[0] != null && !types[0].isEmpty()) {
                    type = types[0];
                }
                intent.setType(type);
                if (types != null && types.length > 1) {
                    intent.putExtra(Intent.EXTRA_MIME_TYPES, types);
                }
                if (params.getMode() == FileChooserParams.MODE_OPEN_MULTIPLE) {
                    intent.putExtra(Intent.EXTRA_ALLOW_MULTIPLE, true);
                }
                try {
                    startActivityForResult(Intent.createChooser(intent, "ফাইল বেছে নিন"), FILE_CHOOSER_REQ);
                } catch (Exception e) {
                    fileCallback = null;
                    return false;
                }
                return true;
            }
        });
        webView.setDownloadListener(new DownloadListener() {
            @Override
            public void onDownloadStart(String url, String userAgent, String contentDisposition,
                                        String mimeType, long contentLength) {
                String fileName = URLUtil.guessFileName(url, contentDisposition, mimeType);
                Toast.makeText(MainActivity.this, "ডাউনলোড হচ্ছে: " + fileName, Toast.LENGTH_SHORT).show();
                new Thread(() -> downloadFile(url, fileName, mimeType)).start();
            }
        });

        webView.loadDataWithBaseURL(null,
                "<html><body style='background:#0f0f17;color:#eee;font-family:sans-serif;"
                        + "display:flex;align-items:center;justify-content:center;height:100vh;margin:0'>"
                        + "<div style='text-align:center'><h2>🎬 ReelStudio AI</h2>"
                        + "<p>চালু হচ্ছে, একটু অপেক্ষা করুন…</p></div></body></html>",
                "text/html", "utf-8", null);
        waitForServerThenLoad();
    }

    // The build number, read from our own package — single source of truth.
    // The app URL carries it as ?v= so a new APK can never show a cached
    // page from the previous build, and the page shows it on the login
    // screen so the running build is always visible.
    private int appVersionCode() {
        try {
            PackageInfo pi = getPackageManager().getPackageInfo(getPackageName(), 0);
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                return (int) pi.getLongVersionCode();
            }
            return pi.versionCode;
        } catch (Exception e) {
            return 0;
        }
    }

    private String appUrl() {
        return APP_URL + "?v=" + appVersionCode();
    }

    private void waitForServerThenLoad() {
        final String url = appUrl();
        new Thread(() -> {
            for (int i = 0; i < 120; i++) {
                try {
                    HttpURLConnection c = (HttpURLConnection) new URL(url).openConnection();
                    c.setConnectTimeout(1000);
                    c.setReadTimeout(1000);
                    int code = c.getResponseCode();
                    c.disconnect();
                    if (code >= 200 && code < 500) {
                        runOnUiThread(() -> webView.loadUrl(url));
                        return;
                    }
                } catch (Exception ignored) {
                }
                try {
                    Thread.sleep(500);
                } catch (InterruptedException ignored) {
                }
            }
            runOnUiThread(() -> Toast.makeText(this,
                    "ইঞ্জিন চালু হয়নি — অ্যাপ আবার খুলুন", Toast.LENGTH_LONG).show());
        }).start();
    }

    private void downloadFile(String urlStr, String fileName, String mimeType) {
        HttpURLConnection conn = null;
        try {
            conn = (HttpURLConnection) new URL(urlStr).openConnection();
            String cookie = CookieManager.getInstance().getCookie(urlStr);
            if (cookie != null) {
                conn.setRequestProperty("Cookie", cookie);
            }
            conn.setConnectTimeout(15000);
            conn.setReadTimeout(60000);
            try (InputStream in = conn.getInputStream()) {
                OutputStream out;
                Uri destUri = null;
                File destFile = null;
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                    ContentValues cv = new ContentValues();
                    cv.put(MediaStore.Downloads.DISPLAY_NAME, fileName);
                    cv.put(MediaStore.Downloads.MIME_TYPE, mimeType != null ? mimeType : "video/mp4");
                    cv.put(MediaStore.Downloads.RELATIVE_PATH, Environment.DIRECTORY_DOWNLOADS + "/ReelStudio");
                    destUri = getContentResolver().insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, cv);
                    if (destUri == null) {
                        throw new Exception("MediaStore insert failed");
                    }
                    out = getContentResolver().openOutputStream(destUri);
                } else {
                    File dir = new File(Environment.getExternalStoragePublicDirectory(
                            Environment.DIRECTORY_DOWNLOADS), "ReelStudio");
                    //noinspection ResultOfMethodCallIgnored
                    dir.mkdirs();
                    destFile = new File(dir, fileName);
                    out = new FileOutputStream(destFile);
                }
                try (OutputStream o = out) {
                    byte[] buf = new byte[16384];
                    int n;
                    while ((n = in.read(buf)) > 0) {
                        o.write(buf, 0, n);
                    }
                }
            }
            runOnUiThread(() -> Toast.makeText(this,
                    "সেভ হয়েছে: Downloads/ReelStudio/" + fileName, Toast.LENGTH_LONG).show());
        } catch (Exception e) {
            Log.e(TAG, "download failed", e);
            runOnUiThread(() -> Toast.makeText(this,
                    "ডাউনলোড ব্যর্থ — আবার চেষ্টা করুন", Toast.LENGTH_LONG).show());
        } finally {
            if (conn != null) {
                conn.disconnect();
            }
        }
    }

    @Override
    protected void onActivityResult(int requestCode, int resultCode, Intent data) {
        super.onActivityResult(requestCode, resultCode, data);
        if (requestCode == UpdateChecker.REQUEST_UNKNOWN_SOURCES) {
            UpdateChecker.onUnknownSourcesResult(this);
            return;
        }
        if (requestCode == FILE_CHOOSER_REQ && fileCallback != null) {
            Uri[] results = null;
            if (resultCode == RESULT_OK && data != null) {
                if (data.getClipData() != null) {
                    int count = data.getClipData().getItemCount();
                    results = new Uri[count];
                    for (int i = 0; i < count; i++) {
                        results[i] = data.getClipData().getItemAt(i).getUri();
                    }
                } else if (data.getData() != null) {
                    results = new Uri[]{data.getData()};
                }
            }
            fileCallback.onReceiveValue(results);
            fileCallback = null;
        }
    }

    @Override
    public void onBackPressed() {
        if (webView != null && webView.canGoBack()) {
            webView.goBack();
        } else {
            moveTaskToBack(true);
        }
    }

    @Override
    protected void onDestroy() {
        if (webView != null) {
            webView.destroy();
        }
        super.onDestroy();
    }
}
