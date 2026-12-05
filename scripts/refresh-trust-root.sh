#!/usr/bin/env bash
# Fetches the current Sigstore public-good trusted root into the NEXT verifier version.
# Run by hand only, in a reviewed PR that also bumps cmd/bridget-verify/VERSION.
# The release workflow never runs this.
set -euo pipefail
cd "$(dirname "$0")/.."
cur=$(cat cmd/bridget-verify/VERSION)
next=$((cur + 1))
mkdir -p "cmd/bridget-verify/trustroot/v${next}"
go run ./scripts/fetchroot > "cmd/bridget-verify/trustroot/v${next}/trusted_root.json"
echo "${next}" > cmd/bridget-verify/VERSION
echo "Wrote trustroot/v${next}. Next: publish verify/v${next}/ (tag a release), then update mcp's verify-pins.json."
