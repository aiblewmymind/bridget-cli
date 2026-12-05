// Package version holds the program version (set at build time) and the state schema.
package version

// Version is set with -ldflags "-X github.com/aiblewmymind/bridget-cli/internal/version.Version=<semver>".
var Version = "0.0.0-dev"

// StateSchema is the state.json schema this binary writes.
const StateSchema = 1
