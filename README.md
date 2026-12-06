# bridget

`bridget` links one folder on your computer to your shared context in Bridget (part of Amplifiers by AI Blew My Mind), and keeps the two in step. It never runs git: the server does every merge.

- Commands: `link`, `sync`, `status`, `brief`, `claim`, `restore`, `update`, `unlink`, `skill install`, `agent`.
- What it touches: only the folder you link, its settings under `~/.amplifiers/`, and, after you agree, a session-start hook and skill for the AI apps you use. Files it would overwrite or delete are copied to a local trash first.
- What it sends: the files in the linked folder (text files and documents such as PDFs and images, skipping code projects and build output), to the Amplifiers server you link it to.

## The background app (optional)

Without it, the folder syncs when an AI opens it and when you run `bridget sync`. With it, a small background app keeps the folder in sync within about a minute, even with your AI apps closed. Nothing installs it without your yes: `bridget link` asks, and the default is no.

- `bridget agent install` starts it now and at every login (a LaunchAgent on macOS, a Scheduled Task on Windows, a systemd user service on Linux; no admin rights).
- `bridget agent uninstall` stops and removes it, and records that you turned it off, so nothing reminds you.
- `bridget agent status` shows whether it is installed and running, and its last report.
- `bridget agent auto-update on|off` chooses how updates arrive.

What it does: every minute it checks the folder and your shared context for changes and syncs when either changed; it does a full pass hourly and after the computer wakes, and reports its health (synced, waiting, needs permission) so your AI can tell you when something needs you. It never confirms a large delete on its own: deletes the safety check would ask about are held until you or your AI approve them, and documents removed from the folder are never deleted from Bridget in the background. Its log is under `~/.amplifiers/logs/`.

Updates ask first by default: once a day it checks for a new version and, if there is one, your AI tells you and you choose when to run `bridget update`. With `bridget agent auto-update on`, it installs new versions itself, after checking their signature, and goes back to the previous version if the new one keeps stopping.

To stop it, run `bridget agent uninstall`. On macOS you can also turn it off under System Settings → General → Login Items; your AI will then mention that the folder hasn't synced in a while.

On macOS, `bridget` is signed with a Developer ID and notarized by Apple, so the folder access you approve once is kept across updates.

## Checking a release

Every release is built by `.github/workflows/release.yml` in this repository and signed with Sigstore. The signature records this repository, the workflow and the release tag, so you (or your AI) can confirm that a download was built from the code you are reading. `bridget update` and the install scripts check this automatically with `bridget-verify`.

## Licence

Source-available, not open source: you may read the code and run the official builds, but not copy or reuse it. See `LICENSE`.

Development: `go test ./... -race`, `go vet ./...`.
