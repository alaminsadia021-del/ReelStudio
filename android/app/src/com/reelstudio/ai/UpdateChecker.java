package com.reelstudio.ai;

import android.app.Activity;
import android.app.AlertDialog;
import android.app.ProgressDialog;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.net.Uri;
import android.os.Build;
import android.provider.Settings;
import android.util.Log;
import android.widget.Toast;

import org.json.JSONObject;

import java.io.BufferedInputStream;
import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;

/**
 * In-app self-update for the ReelStudio Android shell.
 *
 * Source of truth is a small version.json published with the GitHub
 * release (tag v1.0.0) — versionName must stay "1.0.0", so updates are
 * detected by the internal versionCode. When a newer build exists the
 * user is asked in Bengali; on accept the APK downloads inside the app
 * (visible progress) and the system installer opens it. Android always
 * asks the user to tap "Install" once for a sideloaded APK — silent
 * install is not possible, and this class never pretends otherwise.
 * The update installs over the current app (same package, same
 * keystore) so all data is kept.
 */
public class UpdateChecker {
    private static final String TAG = "ReelStudioUpdate";

    /** Request code for the "Install unknown apps" settings screen. */
    public static final int REQUEST_UNKNOWN_SOURCES = 3002;

    private static final String[] VERSION_URLS = {
            "https://github.com/alaminsadia021-del/ReelStudio/releases/download/v1.0.0/version.json",
            "https://raw.githubusercontent.com/alaminsadia021-del/ReelStudio/main/version.json",
    };

    private static String pendingApkUrl;
    private static String pendingNote;
    private static int pendingCode;

    public static String appVersionLabel(Activity activity) {
        return "v1.0.0 (বিল্ড " + currentVersionCode(activity) + ")";
    }

    public static int currentVersionCode(Activity activity) {
        try {
            PackageInfo pi = activity.getPackageManager()
                    .getPackageInfo(activity.getPackageName(), 0);
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                return (int) pi.getLongVersionCode();
            }
            return pi.versionCode;
        } catch (Exception e) {
            return 0;
        }
    }

    /** Check for an update. manual=true shows toasts when up to date / on failure. */
    public static void check(final Activity activity, final boolean manual) {
        new Thread(() -> {
            UpdateInfo info = fetchUpdateInfo();
            if (info == null) {
                if (manual) {
                    activity.runOnUiThread(() -> Toast.makeText(activity,
                            "আপডেট চেক করা যায়নি — ইন্টারনেট দেখে আবার চেষ্টা করুন",
                            Toast.LENGTH_LONG).show());
                }
                return;
            }
            final int current = currentVersionCode(activity);
            if (info.versionCode <= current) {
                if (manual) {
                    activity.runOnUiThread(() -> Toast.makeText(activity,
                            "আপনার অ্যাপ সর্বশেষ সংস্করণে আছে ✓ (v1.0.0, বিল্ড " + current + ")",
                            Toast.LENGTH_LONG).show());
                }
                return;
            }
            pendingApkUrl = info.apkUrl;
            pendingNote = info.note;
            pendingCode = info.versionCode;
            activity.runOnUiThread(() -> showUpdateDialog(activity, info, current));
        }, "rs-update-check").start();
    }

    private static void showUpdateDialog(final Activity activity, final UpdateInfo info, int current) {
        String msg = "নতুন সংস্করণ এসেছে: v1.0.0 (বিল্ড " + info.versionCode + ")\n"
                + "বর্তমান: বিল্ড " + current + "\n\n"
                + (info.note != null && !info.note.isEmpty() ? info.note + "\n\n" : "")
                + "অ্যাপ নিজেই নতুন APK ডাউনলোড করে ইনস্টল করবে — আপনার সব ডেটা আগের মতোই থাকবে। শেষে একবার \"Install\" চাপতে হবে (অ্যান্ড্রয়েডে সাইলেন্ট ইনস্টল হয় না)।";
        new AlertDialog.Builder(activity)
                .setTitle("নতুন আপডেট এসেছে")
                .setMessage(msg)
                .setPositiveButton("এখনই আপডেট করুন", (d, w) -> ensureInstallPermissionThenDownload(activity))
                .setNegativeButton("পরে", null)
                .setCancelable(true)
                .show();
    }

    private static void ensureInstallPermissionThenDownload(Activity activity) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O
                && !activity.getPackageManager().canRequestPackageInstalls()) {
            new AlertDialog.Builder(activity)
                    .setTitle("একবার অনুমতি দিন")
                    .setMessage("APK ইনস্টল করতে প্রথমবার ReelStudio-কে \"অজানা অ্যাপ ইনস্টল\"-এর অনুমতি দিতে হবে। পরের ধাপে \"এই উৎস থেকে অনুমতি দিন\" চালু করে ফিরে আসুন — তারপর ডাউনলোড শুরু হবে।")
                    .setPositiveButton("অনুমতি দিন", (d, w) -> {
                        try {
                            Intent i = new Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                                    Uri.parse("package:" + activity.getPackageName()));
                            activity.startActivityForResult(i, REQUEST_UNKNOWN_SOURCES);
                        } catch (Exception e) {
                            Log.w(TAG, "unknown-sources settings failed", e);
                            Toast.makeText(activity, "সেটিংস খোলা যায়নি — Settings → Apps → ReelStudio → Install unknown apps থেকে অনুমতি দিন", Toast.LENGTH_LONG).show();
                        }
                    })
                    .setNegativeButton("পরে", null)
                    .show();
            return;
        }
        startDownload(activity, pendingApkUrl, pendingNote);
    }

    /** Called from MainActivity.onActivityResult after the unknown-sources screen. */
    public static void onUnknownSourcesResult(Activity activity) {
        boolean allowed = true;
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            allowed = activity.getPackageManager().canRequestPackageInstalls();
        }
        if (allowed && pendingApkUrl != null) {
            startDownload(activity, pendingApkUrl, pendingNote);
        } else if (!allowed) {
            Toast.makeText(activity, "অনুমতি না দিলে আপডেট ইনস্টল করা যাবে না", Toast.LENGTH_LONG).show();
        }
    }

    private static void startDownload(final Activity activity, final String apkUrl, String note) {
        if (apkUrl == null || apkUrl.isEmpty()) {
            Toast.makeText(activity, "আপডেটের লিংক পাওয়া যায়নি", Toast.LENGTH_LONG).show();
            return;
        }
        final ProgressDialog pd = new ProgressDialog(activity);
        pd.setTitle("আপডেট ডাউনলোড হচ্ছে…");
        pd.setMessage("অপেক্ষা করুন — নতুন সংস্করণ ডাউনলোড হচ্ছে");
        pd.setProgressStyle(ProgressDialog.STYLE_HORIZONTAL);
        pd.setCancelable(false);
        pd.setMax(100);
        pd.setProgress(0);
        final boolean[] cancelled = {false};
        pd.setButton(ProgressDialog.BUTTON_NEGATIVE, "বাতিল", (d, w) -> {
            cancelled[0] = true;
            d.dismiss();
        });
        pd.show();

        new Thread(() -> {
            File outFile = null;
            try {
                File dir = new File(activity.getExternalFilesDir("updates").getAbsolutePath());
                //noinspection ResultOfMethodCallIgnored
                dir.mkdirs();
                outFile = new File(dir, "ReelStudio.apk");
                URL url = new URL(apkUrl);
                HttpURLConnection c = (HttpURLConnection) url.openConnection();
                c.setConnectTimeout(15000);
                c.setReadTimeout(60000);
                c.setInstanceFollowRedirects(true);
                c.setRequestProperty("User-Agent", "ReelStudio-Android-Updater");
                int code = c.getResponseCode();
                if (code < 200 || code >= 300) {
                    throw new Exception("HTTP " + code);
                }
                long total = c.getContentLengthLong();
                InputStream in = new BufferedInputStream(c.getInputStream());
                OutputStream out = new FileOutputStream(outFile);
                byte[] buf = new byte[16384];
                long done = 0;
                int n;
                while ((n = in.read(buf)) > 0) {
                    if (cancelled[0]) {
                        in.close();
                        out.close();
                        //noinspection ResultOfMethodCallIgnored
                        outFile.delete();
                        return;
                    }
                    out.write(buf, 0, n);
                    done += n;
                    final long fDone = done;
                    final long fTotal = total;
                    activity.runOnUiThread(() -> {
                        if (fTotal > 0) {
                            int pct = (int) (fDone * 100 / fTotal);
                            pd.setProgress(pct);
                            pd.setMessage(String.format("ডাউনলোড হচ্ছে: %.1f MB / %.1f MB (%d%%)",
                                    fDone / 1048576.0, fTotal / 1048576.0, pct));
                        } else {
                            pd.setMessage(String.format("ডাউনলোড হচ্ছে: %.1f MB",
                                    fDone / 1048576.0));
                        }
                    });
                }
                in.close();
                out.close();
                final File ready = outFile;
                activity.runOnUiThread(() -> {
                    try {
                        pd.dismiss();
                    } catch (Exception ignored) {
                    }
                    installApk(activity, ready);
                });
            } catch (Exception e) {
                Log.e(TAG, "update download failed", e);
                final File partial = outFile;
                if (partial != null) {
                    //noinspection ResultOfMethodCallIgnored
                    partial.delete();
                }
                activity.runOnUiThread(() -> {
                    try {
                        pd.dismiss();
                    } catch (Exception ignored) {
                    }
                    Toast.makeText(activity, "আপডেট ডাউনলোড হয়নি — ইন্টারনেট দেখে আবার চেষ্টা করুন",
                            Toast.LENGTH_LONG).show();
                });
            }
        }, "rs-update-download").start();
    }

    private static void installApk(Activity activity, File apkFile) {
        try {
            Uri uri = Uri.parse("content://com.reelstudio.ai.fileprovider/" + apkFile.getName());
            Intent intent = new Intent(Intent.ACTION_VIEW);
            intent.setDataAndType(uri, "application/vnd.android.package-archive");
            intent.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION | Intent.FLAG_ACTIVITY_NEW_TASK);
            activity.startActivity(intent);
        } catch (Exception e) {
            Log.e(TAG, "installer launch failed", e);
            Toast.makeText(activity, "ইনস্টলার খোলা যায়নি — ফাইলটি ডাউনলোড ফোল্ডার থেকে হাতে ইনস্টল করুন",
                    Toast.LENGTH_LONG).show();
        }
    }

    private static UpdateInfo fetchUpdateInfo() {
        for (String u : VERSION_URLS) {
            try {
                URL url = new URL(u);
                HttpURLConnection c = (HttpURLConnection) url.openConnection();
                c.setConnectTimeout(8000);
                c.setReadTimeout(8000);
                c.setInstanceFollowRedirects(true);
                c.setRequestProperty("User-Agent", "ReelStudio-Android-Updater");
                c.setRequestProperty("Cache-Control", "no-cache");
                if (c.getResponseCode() != 200) {
                    continue;
                }
                ByteArrayOutputStream bos = new ByteArrayOutputStream();
                InputStream in = new BufferedInputStream(c.getInputStream());
                byte[] buf = new byte[4096];
                int n;
                while ((n = in.read(buf)) > 0) {
                    bos.write(buf, 0, n);
                }
                in.close();
                JSONObject j = new JSONObject(bos.toString("UTF-8"));
                int vc = j.optInt("versionCode", 0);
                String apk = j.optString("apkUrl", "");
                if (vc <= 0 || apk.isEmpty()) {
                    continue;
                }
                UpdateInfo info = new UpdateInfo();
                info.versionCode = vc;
                info.versionName = j.optString("versionName", "1.0.0");
                info.apkUrl = apk;
                info.note = j.optString("note", "");
                return info;
            } catch (Exception e) {
                Log.w(TAG, "version check failed for " + u, e);
            }
        }
        return null;
    }

    private static class UpdateInfo {
        int versionCode;
        String versionName;
        String apkUrl;
        String note;
    }
}
