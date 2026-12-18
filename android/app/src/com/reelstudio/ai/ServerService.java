package com.reelstudio.ai;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.app.Service;
import android.content.Intent;
import android.os.Build;
import android.os.IBinder;
import android.os.PowerManager;
import android.util.Log;

import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.io.OutputStream;
import java.util.Map;
import java.util.zip.ZipEntry;
import java.util.zip.ZipInputStream;

/**
 * Runs the ReelStudio Go engine as a local process and keeps it alive
 * while jobs render. The UI is a WebView pointed at 127.0.0.1:8770.
 */
public class ServerService extends Service {
    private static final String TAG = "ReelStudioSvc";
    public static final String ACTION_STOP = "com.reelstudio.ai.STOP";
    private static final int NOTIF_ID = 1001;
    private static final String CHANNEL = "reelstudio";

    private Process process;
    private volatile boolean stopping = false;
    private PowerManager.WakeLock wakeLock;

    @Override
    public IBinder onBind(Intent intent) {
        return null;
    }

    @Override
    public void onCreate() {
        super.onCreate();
        createChannel();
        startForeground(NOTIF_ID, buildNotification());
        PowerManager pm = (PowerManager) getSystemService(POWER_SERVICE);
        if (pm != null) {
            wakeLock = pm.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "ReelStudio:render");
            wakeLock.setReferenceCounted(false);
            wakeLock.acquire();
        }
        startServer();
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        if (intent != null && ACTION_STOP.equals(intent.getAction())) {
            stopping = true;
            if (process != null) {
                process.destroy();
            }
            stopForeground(true);
            stopSelf();
            return START_NOT_STICKY;
        }
        return START_STICKY;
    }

    @Override
    public void onDestroy() {
        stopping = true;
        if (process != null) {
            process.destroy();
        }
        if (wakeLock != null && wakeLock.isHeld()) {
            wakeLock.release();
        }
        super.onDestroy();
    }

    private void startServer() {
        new Thread(() -> {
            while (!stopping) {
                try {
                    runServerOnce();
                } catch (Exception e) {
                    Log.e(TAG, "server crashed", e);
                }
                if (!stopping) {
                    try {
                        Thread.sleep(2000);
                    } catch (InterruptedException ignored) {
                    }
                }
            }
        }, "rs-server").start();
    }

    private static final String ESPEAK_VERSION = "1.52.0-1";

    // Copies the bundled espeak-ng binary and voice-data zip from assets
    // into the app files dir (once per version). The binary is the
    // arm64 build; the zip holds the compiled espeak-ng-data tree
    // (voices, dictionaries, phoneme data — including Bengali "bn").
    private void ensureEspeak(File filesDir, File espeakBin, File espeakData) throws Exception {
        if (!espeakBin.exists() || !espeakBin.canExecute()) {
            try (InputStream in = getAssets().open("espeak-ng");
                 OutputStream out = new FileOutputStream(espeakBin)) {
                byte[] buf = new byte[8192];
                int n;
                while ((n = in.read(buf)) > 0) {
                    out.write(buf, 0, n);
                }
            }
            //noinspection ResultOfMethodCallIgnored
            espeakBin.setExecutable(true, false);
            Log.i(TAG, "espeak-ng binary extracted");
        }
        File marker = new File(espeakData, ".rs-espeak-version");
        boolean ok = false;
        if (marker.exists()) {
            try (InputStream in = new java.io.FileInputStream(marker)) {
                byte[] b = new byte[64];
                int n = in.read(b);
                if (n > 0 && ESPEAK_VERSION.equals(new String(b, 0, n, "UTF-8").trim())) {
                    ok = true;
                }
            } catch (Exception ignored) {
            }
        }
        if (!ok || !new File(espeakData, "phondata").exists()) {
            deleteRecursive(espeakData);
            //noinspection ResultOfMethodCallIgnored
            espeakData.mkdirs();
            try (ZipInputStream zin = new ZipInputStream(getAssets().open("espeak-ng-data.zip"))) {
                ZipEntry e;
                byte[] buf = new byte[8192];
                while ((e = zin.getNextEntry()) != null) {
                    // Zip holds a top-level "espeak-ng-data/" folder; strip it.
                    String name = e.getName();
                    if (name.startsWith("espeak-ng-data/")) {
                        name = name.substring("espeak-ng-data/".length());
                    }
                    if (name.isEmpty()) {
                        continue;
                    }
                    File out = new File(espeakData, name);
                    if (e.isDirectory()) {
                        //noinspection ResultOfMethodCallIgnored
                        out.mkdirs();
                    } else {
                        File parent = out.getParentFile();
                        if (parent != null) {
                            //noinspection ResultOfMethodCallIgnored
                            parent.mkdirs();
                        }
                        try (OutputStream o = new FileOutputStream(out)) {
                            int n;
                            while ((n = zin.read(buf)) > 0) {
                                o.write(buf, 0, n);
                            }
                        }
                    }
                    zin.closeEntry();
                }
            }
            try (OutputStream o = new FileOutputStream(marker)) {
                o.write(ESPEAK_VERSION.getBytes("UTF-8"));
            }
            Log.i(TAG, "espeak-ng-data extracted");
        }
    }

    private static void deleteRecursive(File f) {
        if (f.isDirectory()) {
            File[] kids = f.listFiles();
            if (kids != null) {
                for (File k : kids) {
                    deleteRecursive(k);
                }
            }
        }
        //noinspection ResultOfMethodCallIgnored
        f.delete();
    }

    private void runServerOnce() throws Exception {
        String nativeDir = getApplicationInfo().nativeLibraryDir;
        File filesDir = getFilesDir();
        File dataDir = new File(filesDir, "data");
        //noinspection ResultOfMethodCallIgnored
        dataDir.mkdirs();
        File ext = getExternalFilesDir(null);
        File outRoot = new File(ext != null ? ext : filesDir, "ReelStudio");
        //noinspection ResultOfMethodCallIgnored
        outRoot.mkdirs();
        File caFile = new File(filesDir, "cacert.pem");
        if (!caFile.exists()) {
            try (InputStream in = getAssets().open("cacert.pem");
                 OutputStream out = new FileOutputStream(caFile)) {
                byte[] buf = new byte[8192];
                int n;
                while ((n = in.read(buf)) > 0) {
                    out.write(buf, 0, n);
                }
            } catch (Exception e) {
                Log.w(TAG, "cacert copy failed", e);
            }
        }
        // Bundled Bengali TTS (espeak-ng 1.52.0, arm64) + voice data.
        // Extracted once to the app files dir; the Go engine finds them
        // via RS_ESPEAK / RS_ESPEAK_DATA. Failures are non-fatal: the
        // story engine then reports TTS unavailable and falls back to
        // uploaded-voice mode.
        File espeakBin = new File(filesDir, "espeak-ng");
        File espeakData = new File(filesDir, "espeak-ng-data");
        try {
            ensureEspeak(filesDir, espeakBin, espeakData);
        } catch (Exception e) {
            Log.w(TAG, "espeak setup failed", e);
        }
        String bin = new File(nativeDir, "libreelstudio.so").getAbsolutePath();
        ProcessBuilder pb = new ProcessBuilder(
                bin, "-port", "8770", "-data", dataDir.getAbsolutePath(), "-no-browser");
        Map<String, String> env = pb.environment();
        env.put("RS_FFMPEG", new File(nativeDir, "libffmpeg.so").getAbsolutePath());
        // espeak-ng ships as a native library (libespeak-ng.so) because
        // Android 10+ refuses to exec binaries from the app files dir
        // (SELinux) — that is why voice synthesis failed with an empty
        // error on the phone while it worked under qemu. The files-dir
        // copy stays only as a fallback for older installs.
        File nativeEspeak = new File(nativeDir, "libespeak-ng.so");
        if (nativeEspeak.canExecute()) {
            env.put("RS_ESPEAK", nativeEspeak.getAbsolutePath());
        } else if (espeakBin.canExecute()) {
            env.put("RS_ESPEAK", espeakBin.getAbsolutePath());
        }
        if (new File(espeakData, "phondata").exists()) {
            env.put("RS_ESPEAK_DATA", espeakData.getAbsolutePath());
        }
        env.put("RS_CA_FILE", caFile.getAbsolutePath());
        env.put("SSL_CERT_FILE", caFile.getAbsolutePath());
        env.put("RS_OUTPUT_ROOT", outRoot.getAbsolutePath());
        env.put("HOME", filesDir.getAbsolutePath());
        env.put("TMPDIR", getCacheDir().getAbsolutePath());
        env.put("LD_LIBRARY_PATH", nativeDir);
        pb.directory(filesDir);
        pb.redirectErrorStream(true);
        File logFile = new File(filesDir, "server.log");
        pb.redirectOutput(ProcessBuilder.Redirect.appendTo(logFile));
        process = pb.start();
        Log.i(TAG, "server started");
        process.waitFor();
        Log.w(TAG, "server exited");
    }

    private void createChannel() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            NotificationChannel ch = new NotificationChannel(
                    CHANNEL, "ReelStudio", NotificationManager.IMPORTANCE_LOW);
            ch.setDescription("ReelStudio ইঞ্জিন চলছে");
            NotificationManager nm = getSystemService(NotificationManager.class);
            if (nm != null) {
                nm.createNotificationChannel(ch);
            }
        }
    }

    private Notification buildNotification() {
        Intent open = new Intent(this, MainActivity.class);
        open.setFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP);
        PendingIntent openPi = PendingIntent.getActivity(
                this, 0, open, PendingIntent.FLAG_IMMUTABLE);
        Intent stop = new Intent(this, ServerService.class);
        stop.setAction(ACTION_STOP);
        PendingIntent stopPi = PendingIntent.getService(
                this, 1, stop, PendingIntent.FLAG_IMMUTABLE);
        Notification.Builder b;
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            b = new Notification.Builder(this, CHANNEL);
        } else {
            b = new Notification.Builder(this);
        }
        return b.setContentTitle("ReelStudio AI চলছে")
                .setContentText("ভিডিও তৈরি হচ্ছে — অ্যাপ খুলতে ট্যাপ করুন")
                .setSmallIcon(android.R.drawable.ic_media_play)
                .setContentIntent(openPi)
                .setOngoing(true)
                .addAction(android.R.drawable.ic_menu_close_clear_cancel, "বন্ধ করুন", stopPi)
                .build();
    }
}
