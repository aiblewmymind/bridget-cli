Real Sigstore fixtures from the spike repo `aiblewmymind/bridget-sigstore-spike` (2026-11-29):
- `valid/`: tag `v0.0.2`, workflow `release.yml`, run 46302231602, cosign v2.5.2 `--new-bundle-format`.
- `legacy/`: tag `v0.0.1`, cosign v2 default (legacy) bundle format: must be refused.
- `otherworkflow/`: `0.0.2` signed by `other.yml`: wrong identity.
- `branch/`: signed from `refs/heads/main` (version "main"): wrong ref.
- `trusted_root.json`: Sigstore public-good root fetched 2026-11-29 (same bytes as trustroot/v1).
- `root-notlog.json` (no transparency log) and `root-caexpired.json` (Fulcio CA expired in 2024): stale roots, must fail closed.
