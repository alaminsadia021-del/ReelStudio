# ReelStudio AI — Android

The Android app runs the same Go engine as the Windows app on the phone
(local server on 127.0.0.1:8770, WebView UI, foreground service).

- `app/` — Java shell (MainActivity + ServerService), manifest, resources
- `build-apk.sh` — builds & signs `out/ReelStudio.apk` (arm64-v8a, Android 7+)
  without Gradle (aapt2 + d8 + apksigner)
- `build/build-ffmpeg.sh` — cross-compiles a minimal Android ffmpeg
  (x264 + OpenSSL + libxml2 + MediaCodec) with the NDK

On Android there is no yt-dlp: link extraction uses the native extractor
(`extract_native.go` — YouTube, direct media links, generic page scrape).
File uploads work fully. The signing keystore is kept outside the repo.
