package main

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/aiblewmymind/bridget-cli/internal/api"
	"github.com/aiblewmymind/bridget-cli/internal/config"
	"github.com/aiblewmymind/bridget-cli/internal/creds"
)

// errSignedOut: no credential for the linked server (exit 4).
var errSignedOut = errors.New("signed out")

// clientFor loads config and the machine credential and builds the API client.
func clientFor(label string) (config.Config, *api.Client, error) {
	cfg, err := config.Load()
	if err != nil {
		return cfg, nil, err
	}
	tok, err := creds.Load(cfg.ContextHost)
	if err != nil {
		return cfg, nil, errSignedOut
	}
	if label == "" {
		label = cfg.Label
	}
	return cfg, api.New(cfg.Server, tok, label, nil), nil
}

func printf(w io.Writer, format string, a ...any) { fmt.Fprintf(w, format, a...) }

func humanBytes(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.1f MB", float64(n)/1e6)
	case n >= 1e3:
		return fmt.Sprintf("%.1f KB", float64(n)/1e3)
	}
	return fmt.Sprintf("%d bytes", n)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

var reasonText = map[string]string{
	"ignored": "ignored", "too_large": "too large", "media": "video or audio", "binary": "not a text file or document",
	"symlink": "a link", "placeholder_new": "only in the cloud, not on this computer", "held": "waiting (cloud-only or held)",
	"windows_name": "a name Windows can't use", "case_clash": "clashes with another name", "kind_clash": "a text file and a document share the name",
	"in_project": "inside a code project", "name_refused": "a name the shared context can't store", "server_not_text": "the server copy isn't a text file",
	"conflict": "has a conflict copy", "changed_since_scan": "changed during sync (next time)", "trash_failed": "safety copy failed (kept as is)",
}

func reasonWords(r string) string {
	if t, ok := reasonText[r]; ok {
		return t
	}
	return strings.ReplaceAll(r, "_", " ")
}
