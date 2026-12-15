package com.reelstudio.ai;

import android.content.ContentProvider;
import android.content.ContentValues;
import android.database.Cursor;
import android.net.Uri;
import android.os.ParcelFileDescriptor;

import java.io.File;
import java.io.FileNotFoundException;

/**
 * Minimal read-only content provider that serves the downloaded update
 * APK (stored under getExternalFilesDir("updates")) to the system
 * installer. No androidx dependency — the APK is built without Gradle.
 * Only files inside the updates directory are ever served.
 */
public class ApkFileProvider extends ContentProvider {

    @Override
    public boolean onCreate() {
        return true;
    }

    @Override
    public ParcelFileDescriptor openFile(Uri uri, String mode) throws FileNotFoundException {
        if (getContext() == null || getContext().getExternalFilesDir("updates") == null) {
            throw new FileNotFoundException("updates dir unavailable");
        }
        File dir = getContext().getExternalFilesDir("updates");
        File f = new File(dir, uri.getLastPathSegment());
        File parent = f.getParentFile();
        if (parent == null || !parent.getAbsolutePath().equals(dir.getAbsolutePath()) || !f.isFile()) {
            throw new FileNotFoundException("not found: " + uri);
        }
        return ParcelFileDescriptor.open(f, ParcelFileDescriptor.MODE_READ_ONLY);
    }

    @Override
    public String getType(Uri uri) {
        return "application/vnd.android.package-archive";
    }

    @Override
    public Cursor query(Uri uri, String[] projection, String selection,
                        String[] selectionArgs, String sortOrder) {
        return null;
    }

    @Override
    public Uri insert(Uri uri, ContentValues values) {
        return null;
    }

    @Override
    public int delete(Uri uri, String selection, String[] selectionArgs) {
        return 0;
    }

    @Override
    public int update(Uri uri, ContentValues values, String selection, String[] selectionArgs) {
        return 0;
    }
}
