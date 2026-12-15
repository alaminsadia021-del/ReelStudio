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

# --- Bengali TTS engine (espeak-ng, official upstream MSI) ---
# Story-video mode speaks Bengali through espeak-ng ("bn" voice). The
# Windows installer and portable zip bundle the engine beside the exe so
# fresh installs can render voice without a separate espeak-ng install.
# Pinned to the official 1.52.0 MSI and verified by SHA-256, like yt-dlp.
ESPEAK_VERSION="1.52.0"
ESPEAK_SHA256="7f673c709ea5dd579d3b5ebb98688cc575328a6ab7438d2bc405b88cedaeafb9"
if [ ! -f dist/espeak-ng/espeak_ng.exe ]; then
  echo "Fetching espeak-ng $ESPEAK_VERSION..."
  curl -fsSL -o /tmp/espeak-ng.msi "https://github.com/espeak-ng/espeak-ng/releases/download/$ESPEAK_VERSION/espeak-ng.msi"
  echo "$ESPEAK_SHA256  /tmp/espeak-ng.msi" | sha256sum -c -
  rm -rf dist/espeak-ng && mkdir -p dist/espeak-ng
  7z x -odist/espeak-ng /tmp/espeak-ng.msi > /dev/null
  test -f dist/espeak-ng/espeak_ng.exe
  test -f dist/espeak-ng/libespeak_ng.dll
  test -f dist/espeak-ng/bn_dict
fi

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
# espeak-ng-data: every voice-data file from the MSI except the two binaries.
cp -r dist/espeak-ng/. dist/payload/espeak-ng-data/
rm -f dist/payload/espeak-ng-data/espeak_ng.exe dist/payload/espeak-ng-data/libespeak_ng.dll
cp README.txt dist/payload/
printf "%s" "$VERSION_NUM" > dist/payload/version.txt
cp -r extension dist/payload/extension
cp dist/ReelStudio-Extension.crx dist/payload/extension/
(cd dist/payload && zip -qr ../../installer/payload.zip .)
(cd installer && GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -H windowsgui -X main.setupVersion=$VERSION_NUM -X main.extID=$EXT_ID -X main.extVersion=$EXT_VERSION" -o ../dist/ReelStudio-Setup.exe .)

# --- Extension zip (unpacked folder + crx) ---
rm -rf dist/extzip && mkdir -p dist/extzip
cp -r extension/* dist/extzip/
cp dist/ReelStudio-Extension.crx dist/extzip/
(cd dist/extzip && zip -qr ../ReelStudio-Extension.zip .)

# --- Portable zip ---
echo "Packaging portable..."
rm -rf dist/portable && mkdir -p dist/portable/ReelStudio-Portable
cp dist/ReelStudio.exe dist/yt-dlp.exe dist/ffmpeg.exe dist/portable/ReelStudio-Portable/
cp dist/espeak-ng/espeak_ng.exe dist/espeak-ng/libespeak_ng.dll dist/portable/ReelStudio-Portable/
mkdir -p dist/portable/ReelStudio-Portable/espeak-ng-data
cp -r dist/espeak-ng/. dist/portable/ReelStudio-Portable/espeak-ng-data/
rm -f dist/portable/ReelStudio-Portable/espeak-ng-data/espeak_ng.exe dist/portable/ReelStudio-Portable/espeak-ng-data/libespeak_ng.dll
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
(cd dist/portable && zip -qr ../ReelStudio-Portable.zip ReelStudio-Portable)

ls -lh dist/ReelStudio.exe dist/ReelStudio-Setup.exe dist/ReelStudio-Extension.zip dist/ReelStudio-Portable.zip
echo "Build complete: ReelStudio AI $VERSION"
