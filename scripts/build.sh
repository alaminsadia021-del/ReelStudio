#!/usr/bin/env bash
# ReelStudio AI build script — used by CI and for local builds.
# Usage: bash scripts/build.sh [version]   e.g. bash scripts/build.sh v1.0.0
# Phases (RS_PHASE): full (default) | app (exe only) | installer (reuse dist/ReelStudio.exe)
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION="${1:-v1.0.0}"
VERSION_NUM="${VERSION#v}"
echo "Building ReelStudio AI $VERSION"

mkdir -p dist

# --- Third-party binaries (official upstream builds) ---
# yt-dlp is pinned to a stable release and verified against the official
# SHA2-256SUMS; the weekly yt-dlp watch bumps this pin.
YTDLP_VERSION="2026.12.12"
echo "Fetching yt-dlp $YTDLP_VERSION..."
curl -fsSL -o dist/yt-dlp.exe.tmp "https://github.com/yt-dlp/yt-dlp/releases/download/$YTDLP_VERSION/yt-dlp.exe"
curl -fsSL -o /tmp/yt-dlp-SHA2-256SUMS "https://github.com/yt-dlp/yt-dlp/releases/download/$YTDLP_VERSION/SHA2-256SUMS"
EXPECTED=$(awk '$2=="yt-dlp.exe"{print $1}' /tmp/yt-dlp-SHA2-256SUMS)
echo "$EXPECTED  dist/yt-dlp.exe.tmp" | sha256sum -c -
mv dist/yt-dlp.exe.tmp dist/yt-dlp.exe
if [ ! -f dist/ffmpeg.exe ]; then
  echo "Downloading ffmpeg.exe..."
  curl -fsSL -o /tmp/ffmpeg.zip https://www.gyan.dev/ffmpeg/builds/ffmpeg-release-essentials.zip
  python3 - <<'PY'
import zipfile
z = zipfile.ZipFile("/tmp/ffmpeg.zip")
for n in z.namelist():
    if n.endswith("bin/ffmpeg.exe"):
        open("dist/ffmpeg.exe", "wb").write(z.read(n))
        break
PY
fi

# --- Bengali TTS engine (espeak-ng 1.52.0) ---
# Story-video mode speaks Bengali through espeak-ng ("bn" voice). The
# Windows installer and portable zip bundle the engine beside the exe so
# fresh installs can render voice without a separate espeak-ng install.
#
# Binaries come from the official 1.52.0 MSI (SHA-256 verified, like yt-dlp).
# The voice DATA must NOT come from the MSI: 7z flattens the MSI into a
# single directory, and espeak-ng cannot find any voice in a flat dir
# (voices live at lang/<family>/<lang>, e.g. lang/inc/bn). Shipping the
# flat extraction is exactly how the earlier build broke Bengali TTS.
# So the data is built from the official 1.52.0 source tarball (SHA-256
# verified) with the upstream CMake "data" target, which produces the
# proper hierarchy (voices/!v, lang/inc/bn, bn_dict, phontab, ...).
ESPEAK_VERSION="1.52.0"
ESPEAK_SHA256="7f673c709ea5dd579d3b5ebb98688cc575328a6ab7438d2bc405b88cedaeafb9"
ESPEAK_SRC_SHA256="bb4338102ff3b49a81423da8a1a158b420124b055b60fa76cfb4b18677130a23"
if [ ! -f dist/espeak-ng/espeak_ng.exe ]; then
  echo "Fetching espeak-ng $ESPEAK_VERSION (MSI, binaries only)..."
  curl -fsSL -o /tmp/espeak-ng.msi "https://github.com/espeak-ng/espeak-ng/releases/download/$ESPEAK_VERSION/espeak-ng.msi"
  echo "$ESPEAK_SHA256  /tmp/espeak-ng.msi" | sha256sum -c -
  rm -rf dist/espeak-ng && mkdir -p dist/espeak-ng
  7z x -odist/espeak-ng /tmp/espeak-ng.msi > /dev/null
  test -f dist/espeak-ng/espeak_ng.exe
  test -f dist/espeak-ng/libespeak_ng.dll
fi
if [ ! -f dist/espeak-data-build/espeak-ng-data/lang/inc/bn ]; then
  echo "Building espeak-ng voice data $ESPEAK_VERSION from source..."
  curl -fsSL -o /tmp/espeak-ng-src.tar.gz "https://github.com/espeak-ng/espeak-ng/archive/refs/tags/$ESPEAK_VERSION.tar.gz"
  echo "$ESPEAK_SRC_SHA256  /tmp/espeak-ng-src.tar.gz" | sha256sum -c -
  rm -rf dist/espeak-data-build /tmp/espeak-data-src
  mkdir -p /tmp/espeak-data-src
  tar xzf /tmp/espeak-ng-src.tar.gz -C /tmp/espeak-data-src --strip-components=1
  cmake -S /tmp/espeak-data-src -B dist/espeak-data-build -DCMAKE_BUILD_TYPE=Release -DUSE_LIBPCAUDIO=OFF -DUSE_LIBSONIC=OFF -DUSE_MBROLA=OFF -DUSE_KLATT=ON -DUSE_ASYNC=ON > /dev/null
  cmake --build dist/espeak-data-build --target data > /dev/null
  test -f dist/espeak-data-build/espeak-ng-data/lang/inc/bn
  test -f dist/espeak-data-build/espeak-ng-data/bn_dict
  test -d dist/espeak-data-build/espeak-ng-data/voices/!v
fi

# verify_espeak_data <data-dir>: fail the build unless the packaged data
# tree actually yields the Bengali voice through the 1.52.0 engine.
# Uses the host espeak-ng binary built from the same 1.52.0 source above.
verify_espeak_data() {
  local dir="$1" host_bin="dist/espeak-data-build/src/espeak-ng"
  test -x "$host_bin"
  ESPEAK_DATA_PATH="$dir" "$host_bin" --voices=bn | grep -q "Bengali"
  ESPEAK_DATA_PATH="$dir" "$host_bin" -v bn -p 50 -s 120 -w /tmp/espeak-verify.wav "আমি" 2>/dev/null
  test -s /tmp/espeak-verify.wav
  echo "espeak-ng data OK: bn voice found in $dir"
}

# --- Version info + icon resources ---
go install github.com/josephspurrier/goversioninfo/cmd/goversioninfo@latest
export PATH="$PATH:$(go env GOPATH)/bin"
python3 - <<PY
import json
for path in ["versioninfo.json", "installer/versioninfo.json"]:
    d = json.load(open(path))
    parts = [p.split("-")[0].split("+")[0] or "0" for p in "$VERSION_NUM".split(".")]
    maj, minr, pat = (parts + ["0", "0", "0"])[:3]
    fv = {"Major": int(maj), "Minor": int(minr), "Patch": int(pat), "Build": 0}
    d["FixedFileInfo"]["FileVersion"] = fv
    d["FixedFileInfo"]["ProductVersion"] = fv
    d["StringFileInfo"]["FileVersion"] = "$VERSION_NUM"
    d["StringFileInfo"]["ProductVersion"] = "$VERSION_NUM"
    json.dump(d, open(path, "w"), indent=2)
PY
goversioninfo -o rsrc_windows_amd64.syso versioninfo.json
(cd installer && goversioninfo -o rsrc_windows_amd64.syso versioninfo.json)

# --- App ---
if [ "${RS_PHASE:-full}" != "installer" ]; then
  echo "Building ReelStudio.exe..."
  GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H windowsgui -X main.version=$VERSION_NUM" -o dist/ReelStudio.exe .
  go vet ./... || true
  go test ./... || true
else
  echo "Phase 'installer': keeping existing dist/ReelStudio.exe (signed build)."
fi

if [ "${RS_PHASE:-full}" = "app" ]; then
  echo "Phase 'app' complete (installer skipped)."
  exit 0
fi

# --- Browser extension CRX (for registry auto-install) ---
echo "Packing extension CRX..."
go run ./tools/packcrx.go extension dist/extension-key.pem dist/ReelStudio-Extension.crx dist/extension-id.txt
EXT_ID="$(cat dist/extension-id.txt)"
EXT_VERSION="$(python3 -c "import json;print(json.load(open('extension/manifest.json'))['version'])")"
echo "Extension ID: $EXT_ID (v$EXT_VERSION)"

# --- Payload + installer ---
echo "Packaging installer..."
rm -rf dist/payload && mkdir -p dist/payload
cp dist/ReelStudio.exe dist/yt-dlp.exe dist/ffmpeg.exe dist/payload/
cp dist/espeak-ng/espeak_ng.exe dist/espeak-ng/libespeak_ng.dll dist/payload/
mkdir -p dist/payload/espeak-ng-data
# espeak-ng-data: the voice-data tree built from source above (proper
# hierarchy: voices/!v, lang/inc/bn, bn_dict, ...). Never copy the flat
# MSI extraction here — espeak-ng finds no voice in a flat directory.
cp -r dist/espeak-data-build/espeak-ng-data/. dist/payload/espeak-ng-data/
verify_espeak_data dist/payload/espeak-ng-data
cp README.txt dist/payload/
printf "%s" "$VERSION_NUM" > dist/payload/version.txt
cp -r extension dist/payload/extension
cp dist/ReelStudio-Extension.crx dist/payload/extension/
# NB: remove the old zips first — `zip` updates in place and never deletes
# stale entries, so a renamed/removed file (like the old flat
# espeak-ng-data files) would otherwise stay in the shipped archive.
(cd dist/payload && rm -f ../../installer/payload.zip && zip -qr ../../installer/payload.zip .)
(cd installer && GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H windowsgui -X main.setupVersion=$VERSION_NUM -X main.extID=$EXT_ID -X main.extVersion=$EXT_VERSION" -o ../dist/ReelStudio-Setup.exe .)

# --- Extension zip (unpacked folder + crx) ---
rm -rf dist/extzip && mkdir -p dist/extzip
cp -r extension/* dist/extzip/
cp dist/ReelStudio-Extension.crx dist/extzip/
(cd dist/extzip && rm -f ../ReelStudio-Extension.zip && zip -qr ../ReelStudio-Extension.zip .)

# --- Portable zip ---
echo "Packaging portable..."
rm -rf dist/portable && mkdir -p dist/portable/ReelStudio-Portable
cp dist/ReelStudio.exe dist/yt-dlp.exe dist/ffmpeg.exe dist/portable/ReelStudio-Portable/
cp dist/espeak-ng/espeak_ng.exe dist/espeak-ng/libespeak_ng.dll dist/portable/ReelStudio-Portable/
mkdir -p dist/portable/ReelStudio-Portable/espeak-ng-data
cp -r dist/espeak-data-build/espeak-ng-data/. dist/portable/ReelStudio-Portable/espeak-ng-data/
verify_espeak_data dist/portable/ReelStudio-Portable/espeak-ng-data
printf "ReelStudio portable mode: data and videos stay in this folder.\r\n" > dist/portable/ReelStudio-Portable/portable.txt
cp README.txt dist/portable/ReelStudio-Portable/
cp -r extension dist/portable/ReelStudio-Portable/extension
cp dist/ReelStudio-Extension.crx dist/portable/ReelStudio-Portable/extension/
python3 - "$EXT_ID" "$EXT_VERSION" <<'PYEOF'
import sys
ext_id, ext_ver = sys.argv[1], sys.argv[2]
add = f"""@echo off
echo ReelStudio browser extension auto-add...
set "CRX=%~dp0extension\ReelStudio-Extension.crx"
if exist "%ProgramFiles%\Google\Chrome\Application\chrome.exe" (
  reg add "HKCU\Software\Google\Chrome\Extensions\{ext_id}" /v path /t REG_SZ /d "%CRX%" /f >nul
  reg add "HKCU\Software\Google\Chrome\Extensions\{ext_id}" /v version /t REG_SZ /d "{ext_ver}" /f >nul
  echo Chrome: done
)
if exist "%ProgramFiles(x86)%\Microsoft\Edge\Application\msedge.exe" (
  reg add "HKCU\Software\Microsoft\Edge\Extensions\{ext_id}" /v path /t REG_SZ /d "%CRX%" /f >nul
  reg add "HKCU\Software\Microsoft\Edge\Extensions\{ext_id}" /v version /t REG_SZ /d "{ext_ver}" /f >nul
  echo Edge: done
)
if exist "%ProgramFiles%\BraveSoftware\Brave-Browser\Application\brave.exe" (
  reg add "HKCU\Software\BraveSoftware\Brave-Browser\Extensions\{ext_id}" /v path /t REG_SZ /d "%CRX%" /f >nul
  reg add "HKCU\Software\BraveSoftware\Brave-Browser\Extensions\{ext_id}" /v version /t REG_SZ /d "{ext_ver}" /f >nul
  echo Brave: done
)
echo.
echo Browser restart korle extension jog korar prompt ashbe - "Add extension" chapben.
pause
"""
remove = f"""@echo off
echo ReelStudio browser extension remove...
reg delete "HKCU\Software\Google\Chrome\Extensions\{ext_id}" /f >nul 2>&1
reg delete "HKCU\Software\Microsoft\Edge\Extensions\{ext_id}" /f >nul 2>&1
reg delete "HKCU\Software\BraveSoftware\Brave-Browser\Extensions\{ext_id}" /f >nul 2>&1
echo Done. Browser thekeo chrome://extensions page-e giye extension-ti soriye din.
pause
"""
readme = """ReelStudio AI — Portable
========================

1. ReelStudio.exe double-click kore chalan — install lagbe na.
2. Account, history, settings — sob ei folder-er "data" folder-e thakbe.
   Toiri video "Videos" folder-e save hobe. Folder-ti onno drive/pendrive-e
   nileo sob sathe jabe.
3. Browser extension jog korte "Add-Extension.bat" ekbar chalan, tarpor
   browser restart kore "Add extension" prompt-e click korun.
   Extension sorate "Remove-Extension.bat" chalan.
   Note: folder sorale (move korle) Add-Extension.bat abar chalate hobe.
4. Super admin email diye register korlei Agency Unlimited + admin panel paben.
"""
base = "dist/portable/ReelStudio-Portable/"
open(base + "Add-Extension.bat", "w", newline="\r\n").write(add)
open(base + "Remove-Extension.bat", "w", newline="\r\n").write(remove)
open(base + "README-PORTABLE.txt", "w", newline="\r\n").write(readme)
PYEOF
(cd dist/portable && rm -f ../ReelStudio-Portable.zip && zip -qr ../ReelStudio-Portable.zip ReelStudio-Portable)

ls -lh dist/ReelStudio.exe dist/ReelStudio-Setup.exe dist/ReelStudio-Extension.zip dist/ReelStudio-Portable.zip
echo "Build complete: ReelStudio AI $VERSION"
