# ReelStudio AI

Turn long videos into reels — and whole dramas/movies into short story
summaries — with automatic highlight detection. ReelStudio AI is a free,
open-source Windows desktop app (Go + yt-dlp + ffmpeg) with a premium
Bengali/English interface.

![ReelStudio AI icon](icon-master.png)

## Features

- **AI highlight reels** — paste a YouTube/Facebook/Instagram/TikTok or live
  link (or upload a file, fully offline); scene + dialogue-energy analysis
  finds the best moments and renders 4 reels for free.
- **Story Summary** — a 1–3 hour drama or movie becomes a ~12-minute summary
  built from the main dialogue scenes of every chapter, with background
  music mixing, logo placement, and 9:16 / 16:9 / 1:1 / 4:5 output.
- **Auto subtitles** — captions downloaded from the source (or your own
  .srt), burned in with correct Bengali shaping (HarfBuzz).
- **AI captions & hashtags**, silence auto-cut (jump cuts), cinematic zoom,
  speed control, color enhance, fades.
- **Editor** — re-cut any reel (start/end, aspect, text, logo) and re-render.
- **Batch mode** (up to 20 links), **brand kit** (saved logo/music/text),
  platform presets, and a **thumbnail maker**.
- **Publish scheduler + analytics**, render history, notifications.
- **Local accounts & plans** (Free/Pro/Agency), an admin panel with
  subscription control, manual bKash/Nagad/Stripe-link payments.
- **Security** — AES-256 encrypted local store, PIN lock, Windows Hello
  (WebAuthn) sign-in, password-encrypted backups, cloud-folder sync.
- **Offline-friendly** — job queue persists and auto-resumes; file uploads
  work with no internet at all.
- **Browser extension** — right-click a video page → "Send to ReelStudio".

## Download

Get the latest Windows installer from the
[Releases page](https://github.com/alaminsadia021-del/ReelStudio/releases).
Run `ReelStudio-Setup.exe`; updates install in place over older versions.

This project uses the **SignPath Foundation** for code signing (see
"Code signing policy" below). Until the first signed release is published,
Windows SmartScreen may show a warning for the unsigned installer —
choose **More info → Run anyway**.

## Build from source

Requirements: Go 1.23+, `zip`, `curl`, `python3`.

```bash
bash scripts/build.sh v1.1.0
```

This downloads the official yt-dlp and ffmpeg Windows builds, generates
version/icon resources, builds `ReelStudio.exe`, and packages
`ReelStudio-Setup.exe` plus `ReelStudio-Extension.zip` into `dist/`.
CI does the same on every push (`.github/workflows/build.yml`) and
publishes signed releases on version tags (`.github/workflows/release.yml`).

## Code signing policy

Free code signing provided by [SignPath.io](https://signpath.io),
certificate by [SignPath Foundation](https://signpath.org).

- **Committers and reviewers:** Al Amin (repository owner) is the sole
  committer and reviewer. All changes are committed directly by the
  maintainer; there are no other committers.
- **Approvers:** Release signing requests are approved manually by the
  maintainer in SignPath before any signed artifact is published.
- **What is signed:** `ReelStudio.exe` and `ReelStudio-Setup.exe` built by
  the GitHub Actions release workflow from tagged source in this
  repository. Third-party binaries bundled in the installer (yt-dlp,
  ffmpeg) are the unmodified official upstream builds and are not signed
  by this project.

See [docs/SIGNING.md](docs/SIGNING.md) for the release signing procedure.

## Privacy

ReelStudio AI collects no user data; everything stays on your computer.
See [PRIVACY.md](PRIVACY.md).

## License

[MIT](LICENSE). Bundled third-party tools keep their own licenses:
[yt-dlp](https://github.com/yt-dlp/yt-dlp) (Unlicense) and
[ffmpeg](https://ffmpeg.org) (LGPL/GPL builds from gyan.dev). The Hind
Siliguri font is licensed under the SIL Open Font License.

Please only process videos you own or have permission to use.
