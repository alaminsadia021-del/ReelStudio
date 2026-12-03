# Release signing with SignPath

ReelStudio AI releases are code-signed through the
[SignPath Foundation](https://signpath.org) free program for open-source
projects, so Windows users get a trusted installer without SmartScreen
warnings.

## How a release is signed

1. The maintainer pushes a version tag (e.g. `v1.2.0`).
2. `.github/workflows/release.yml` builds `ReelStudio.exe` on a
   GitHub-hosted runner and submits it to SignPath as a signing request
   (project `reelstudio`, artifact configuration `reelstudio-exe`).
3. The maintainer reviews and **manually approves** the request in
   SignPath. The signed exe is downloaded back into the workflow.
4. The installer is rebuilt around the signed exe and submitted as a
   second signing request (`reelstudio-setup`), again manually approved.
5. The workflow publishes the GitHub Release with the signed
   `ReelStudio-Setup.exe`.

Signing steps are skipped automatically until the repository secret
`SIGNPATH_API_TOKEN` and variable `SIGNPATH_ORGANIZATION_ID` are set, so
unsigned releases keep working before SignPath approval.

## SignPath console setup (after Foundation approval)

- Project slug: `reelstudio`
- Signing policy slug: `release-signing` (manual approval)
- Trusted build system: GitHub Actions for this repository
- Artifact configurations:
  - `reelstudio-exe` — signs `ReelStudio.exe` (PE file, Authenticode)
  - `reelstudio-setup` — signs `ReelStudio-Setup.exe` (PE file, Authenticode)
- Repository secret `SIGNPATH_API_TOKEN`: SignPath CI user API token
- Repository variable `SIGNPATH_ORGANIZATION_ID`: SignPath organization ID

## Code signing policy

Free code signing provided by SignPath.io, certificate by SignPath
Foundation. The maintainer (Al Amin) is the sole committer, reviewer,
and signing approver for this project.
