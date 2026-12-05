# bridget

`bridget` links one folder on your computer to your shared context in Bridget (part of Amplifiers by AI Blew My Mind), and keeps the two in step. It never runs git: the server does every merge.

- Commands: `link`, `sync`, `status`, `brief`, `claim`, `restore`, `update`, `unlink`, `skill install`.
- What it touches: only the folder you link, its settings under `~/.amplifiers/`, and, after you agree, a session-start hook and skill for the AI apps you use. Files it would overwrite or delete are copied to a local trash first.
- What it sends: the files in the linked folder (text files and documents such as PDFs and images, skipping code projects and build output), to the Amplifiers server you link it to.

## Checking a release

Every release is built by `.github/workflows/release.yml` in this repository and signed with Sigstore. The signature records this repository, the workflow and the release tag, so you (or your AI) can confirm that a download was built from the code you are reading. `bridget update` and the install scripts check this automatically with `bridget-verify`.

## Licence

Source-available, not open source: you may read the code and run the official builds, but not copy or reuse it. See `LICENSE`.

Development: `go test ./... -race`, `go vet ./...`.
