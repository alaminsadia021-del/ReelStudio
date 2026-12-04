#!/bin/bash
set -e
cd ~/workspace/reelstudio-android/build
NDK=$PWD/android-ndk-r27c
TC=$NDK/toolchains/llvm/prebuilt/linux-x86_64
export PATH=$TC/bin:$PATH
export ANDROID_NDK_ROOT=$NDK
PREFIX=$PWD/prefix
mkdir -p $PREFIX
API=24
export CC=aarch64-linux-android${API}-clang
export CXX=aarch64-linux-android${API}-clang++
export AR=llvm-ar RANLIB=llvm-ranlib STRIP=llvm-strip NM=llvm-nm LD=ld.lld
JOBS=4

echo "=== OpenSSL ==="
if [ ! -f $PREFIX/lib/libssl.a ]; then
  rm -rf openssl-3.3.2 && tar --no-same-owner -xzf openssl.tar.gz
  cd openssl-3.3.2
  ./Configure android-arm64 -D__ANDROID_API__=$API no-shared no-tests no-apps --prefix=$PREFIX --openssldir=$PREFIX/ssl >/dev/null
  make -j$JOBS >/dev/null
  make install_sw >/dev/null
  cd ..
fi
echo "openssl done"

echo "=== x264 ==="
if [ ! -f $PREFIX/lib/libx264.a ]; then
  rm -rf x264-stable && tar --no-same-owner -xjf x264.tar.bz2
  cd x264-stable
  ./configure --host=aarch64-linux-android --enable-static --enable-pic --disable-cli --disable-opencl --prefix=$PREFIX >/dev/null
  make -j$JOBS >/dev/null
  make install >/dev/null
  cd ..
fi
echo "x264 done"

echo "=== libxml2 ==="
if [ ! -f $PREFIX/lib/libxml2.a ]; then
  rm -rf libxml2-2.13.8 && tar --no-same-owner -xJf libxml2.tar.xz
  cd libxml2-2.13.8
  CFLAGS="-fPIC -O3" ./configure --host=aarch64-linux-android --disable-shared --enable-static \
    --without-python --without-iconv --without-lzma --without-zlib \
    --without-readline --without-http --without-ftp --without-modules \
    --prefix=$PREFIX >/dev/null
  make -j$JOBS >/dev/null
  make install >/dev/null
  cd ..
fi
echo "libxml2 done"

echo "=== ffmpeg ==="
rm -rf ffmpeg-7.1.1 && tar --no-same-owner -xJf ffmpeg.tar.xz
cd ffmpeg-7.1.1
export PKG_CONFIG_PATH=$PREFIX/lib/pkgconfig
./configure \
  --prefix=$PREFIX \
  --target-os=android --arch=aarch64 --cpu=armv8-a \
  --cc=$CC --cxx=$CXX --ar=$AR --ranlib=$RANLIB --strip=$STRIP --nm=$NM \
  --enable-cross-compile \
  --sysroot=$TC/sysroot \
  --extra-cflags="-I$PREFIX/include -O3" \
  --extra-ldflags="-L$PREFIX/lib" \
  --pkg-config-flags="--static" \
  --enable-gpl --enable-version3 \
  --enable-libx264 --enable-openssl --enable-libxml2 --enable-mediacodec --enable-jni \
  --enable-network \
  --disable-shared --enable-static \
  --disable-doc --disable-ffplay --disable-ffprobe --disable-ffplay \
  --disable-everything \
  --enable-protocol=file,http,https,tcp,tls,crypto,data,pipe,cache,async \
  --enable-demuxers --enable-decoders --enable-parsers --enable-bsfs \
  --enable-muxer=mp4,mov,null,image2,mp3,adts,wav \
  --enable-encoder=libx264,h264_mediacodec,aac,mjpeg,png,pcm_s16le,wrapped_avframe \
  --enable-filter=scale,crop,pad,gblur,overlay,zoompan,xfade,fps,select,metadata,format,setsar,split,fade,eq,unsharp,cropdetect,thumbnail,trim,setpts,color,concat,aresample,asetnsamples,astats,ametadata,asplit,highpass,lowpass,amix,afade,acrossfade,atrim,asetpts,atempo,volume,dynaudnorm,silencedetect,anull,null,aformat,buffer,abuffer,buffersink,abuffersink \
  --enable-indev=lavfi \
  --disable-outdevs \
  2>&1 | tail -20
make -j$JOBS >/dev/null
make install >/dev/null
cd ..
llvm-strip $PREFIX/bin/ffmpeg
ls -la $PREFIX/bin/ffmpeg
echo FFMPEG_BUILD_DONE
