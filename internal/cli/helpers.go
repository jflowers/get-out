package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// safePreview returns a masked preview of a credential string to avoid
// exposing full tokens in terminal output or logs.
func safePreview(s string) string {
	if len(s) < 19 {
		return "[" + fmt.Sprintf("%d chars]", len(s))
	}
	return s[:15] + "..." + s[len(s)-4:]
}

// truncateURL shortens a URL for display.
func truncateURL(url string) string {
	if len(url) > 60 {
		return url[:57] + "..."
	}
	return url
}

// isTerminal returns true when stdin is a real TTY (interactive terminal).
// Used to decide whether to show spinners and interactive prompts.
func isTerminal() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// hasTraversalSegments reports whether any segment of p is exactly "..": the
// same path-safety rule pkg/collector's scope and state loaders apply at their
// boundaries (their unexported containsTraversalSegments). It is centralized
// here so every command resolving a user-supplied root — collect's --config
// raw tree, init's scaffolded config root, doctor's config and dataDir
// probes, status's collector-state path — applies one guard and rejects a
// traversing value outright, before any Stat can touch a path outside the
// intended root (SC-004; the SC-003/FR-003 dataDir boundary). The rule, not
// a shared implementation, is the contract: pkg/collector's helper is
// unexported, and this package owns the root resolutions its commands guard.
func hasTraversalSegments(p string) bool {
	for _, seg := range strings.Split(p, string(filepath.Separator)) {
		if seg == ".." {
			return true
		}
	}
	return false
}
