#!/bin/bash
# Builds ReelStudio.apk (arm64-v8a) without Gradle:
# Go engine + custom ffmpeg as native libs, Java shell, aapt2/d8/apksigner.
set -e
cd ~/workspace/reelstudio-android
export JAVA_HOME=$HOME/workspace/tools/android/jdk17
export PATH=$JAVA_HOME/bin:$HOME/workspace/tools/go/bin:$PATH
SDK=$HOME/workspace/tools/android/sdk
BT=$SDK/build-tools/34.0.0
ANDROID_JAR=$SDK/platforms/android-34/android.jar
APP=$PWD/app
OUT=$PWD/out
rm -rf $OUT && mkdir -p $OUT

echo "=== Go engine (android/arm64) ==="
cd ~/workspace/reelstudio
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go build -ldflags="-s -w -X main.buildCode=6" -o $APP/jniLibs/arm64-v8a/libreelstudio.so .
cd ~/workspace/reelstudio-android

echo "=== ffmpeg ==="
cp build/prefix/bin/ffmpeg $APP/jniLibs/arm64-v8a/libffmpeg.so

echo "=== espeak-ng (as native lib: Android 10+ only execs binaries from the native lib dir) ==="
cp build/espeak-ng/build-android/src/espeak-ng $APP/jniLibs/arm64-v8a/libespeak-ng.so

echo "=== resources ==="
$BT/aapt2 compile --dir $APP/res -o $OUT/res.zip
$BT/aapt2 link -o $OUT/base.apk -I $ANDROID_JAR \
  --manifest $APP/AndroidManifest.xml \
  -A $APP/assets \
  --java $OUT/gen \
  --min-sdk-version 24 --target-sdk-version 34 \
  --version-code 6 --version-name 1.0.0 \
  $OUT/res.zip

echo "=== java ==="
mkdir -p $OUT/classes
find $APP/src $OUT/gen -name "*.java" > $OUT/sources.txt
javac -encoding UTF-8 -source 17 -target 17 -cp $ANDROID_JAR -d $OUT/classes @$OUT/sources.txt
$BT/d8 --lib $ANDROID_JAR --min-api 24 --output $OUT $OUT/classes/com/reelstudio/ai/*.class

echo "=== package ==="
cd $OUT
cp base.apk unsigned.apk
mkdir -p lib/arm64-v8a
cp $APP/jniLibs/arm64-v8a/*.so lib/arm64-v8a/
zip -q unsigned.apk classes.dex
zip -q -0 unsigned.apk lib/arm64-v8a/libreelstudio.so lib/arm64-v8a/libffmpeg.so lib/arm64-v8a/libespeak-ng.so
$BT/zipalign -f 4 unsigned.apk aligned.apk

echo "=== sign ==="
KS=$PWD/../reelstudio.keystore
if [ ! -f "$KS" ]; then
  KS_PASS=$(head -c 18 /dev/urandom | base64 | tr -d '/+=' | head -c 20)
  keytool -genkeypair -keystore "$KS" -alias reelstudio -keyalg RSA -keysize 2048 \
    -validity 10000 -storepass "$KS_PASS" -keypass "$KS_PASS" \
    -dname "CN=ReelStudio AI, O=Al Amin, C=BD" >/dev/null 2>&1
  printf 'storepass=%s\nkeypass=%s\nalias=reelstudio\n' "$KS_PASS" "$KS_PASS" > $PWD/../keystore.properties
  chmod 600 $PWD/../keystore.properties "$KS"
  echo "keystore created"
fi
KS_PASS=$(grep storepass $PWD/../keystore.properties | cut -d= -f2)
$BT/apksigner sign --ks "$KS" --ks-pass pass:"$KS_PASS" --key-pass pass:"$KS_PASS" \
  --out $OUT/ReelStudio.apk aligned.apk
$BT/apksigner verify --print-certs $OUT/ReelStudio.apk | head -3
$BT/aapt2 dump badging $OUT/ReelStudio.apk | head -6
ls -la $OUT/ReelStudio.apk
sha256sum $OUT/ReelStudio.apk
echo APK_BUILD_DONE
