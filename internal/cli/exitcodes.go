package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/jflowers/get-out/pkg/collector"
)

// ExitCode defines the stable process exit codes shared by every
// subcommand (collect FR-015; 008 FR-011). Launchd and alerting
// distinguish failure classes without parsing logs, so the numeric
// vocabulary is global rather than per-command, and ExitCode maps any
// unclassified error to ExitUnexpected 1. The 008 `calibrate` and
// `verify` commands reuse these constants instead of declaring their
// own — every value their contracts require (contracts/calibrate.md
// and contracts/verify.md, §Exit Codes) already exists:
//
//	calibrate  ExitSuccess      0  measurement completed; per-size
//	                              failures are reported in the table
//	                              as error% + reason, not fatal
//	           ExitBadArgs      2  --batch-sizes/--iterations out of
//	                              range, bad --endpoint URL, flag parse
//	           ExitConfigScope  3  unreadable --message-file,
//	                              unwritable --output
//	           ExitClassifier   6  every Classify call failed (Ollama
//	                              unreachable/model missing — the same
//	                              classifier-down class as collect)
//
//	verify     ExitSuccess      0  census and diff completed; report
//	                              `flag` entries do NOT change the exit
//	                              code (FR-007: shortfall is explained,
//	                              not failed)
//	           ExitBadArgs      2  unknown --output format, flag parse
//	           ExitConfigScope  3  archive root missing/unreadable,
//	                              census walk error
//
// Neither command uses ExitAuth 4, ExitTransport 5, or ExitPartial 7:
// calibrate contacts no Slack session or ingest, and verify is a
// read-only local walk. ExitConfigScope is broader than its
// collect-scoped inline examples suggest — it is the config/file-
// environment class (unreadable inputs, unwritable outputs, missing
// archive roots) that both 008 contracts pin as exit 3.
const (
	ExitSuccess     = 0 // success or empty no-new-data
	ExitUnexpected  = 1 // unexpected internal error
	ExitBadArgs     = 2 // bad flags or unknown --conversation ID
	ExitConfigScope = 3 // missing scope, corrupt state, unconfigured ingestEndpoint, state save failure
	ExitAuth        = 4 // Slack auth / credential extraction failure
	ExitTransport   = 5 // SSH forward or ingest unreachable (connection refused, 5xx, 413, timeout)
	ExitClassifier  = 6 // Ollama/classifier down
	ExitPartial     = 7 // at least one conversation failed but at least one succeeded (non-auth/transport/classifier)
)

// ExitError wraps a failure with a stable exit code.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string { return e.Err.Error() }
func (e *ExitError) Unwrap() error { return e.Err }

// ExitCode returns the process exit code for err (0 when nil).
func ExitCode(err error) int {
	var ee *ExitError
	if errors.As(err, &ee) {
		return ee.Code
	}
	if err == nil {
		return ExitSuccess
	}
	return ExitUnexpected
}

// errClassifierDown is the classifier-failure sentinel: the redaction
// stage wraps every classification failure in it (fail-closed per FR-005)
// so exit-code classification recognizes the class precisely through
// errors.Is — see IsClassifierError.
var errClassifierDown = errors.New("classifier: unavailable")

// IsClassifierError checks the chain for a classifier failure.
func IsClassifierError(err error) bool { return errors.Is(err, errClassifierDown) }

// collectExitError decides the exit error for a completed run (T013, FR-015).
// Precedence: auth (4) > transport (5) > classifier (6) > partial (7) > all-failed/config (3).
func collectExitError(summary *collector.RunSummary, runErr error) error {
	if runErr != nil {
		// Classify runErr first.
		if collector.IsStateError(runErr) {
			return &ExitError{Code: ExitConfigScope, Err: fmt.Errorf("collect: %w", runErr)}
		}
		if collector.IsAuthError(runErr) {
			return &ExitError{Code: ExitAuth, Err: fmt.Errorf("collect: %w", runErr)}
		}
		// A single runErr carries one failure, so these checks classify it
		// rather than rank competing classes: the classifier sentinel is
		// precise and is tried before the transport substring heuristic,
		// so a classifier failure whose text happens to mention a
		// transport needle still exits 6. The class-coexistence
		// precedence — transport over classifier — lives in the
		// per-conversation aggregation below, where distinct
		// conversations fail with distinct classes (FR-015).
		if IsClassifierError(runErr) {
			return &ExitError{Code: ExitClassifier, Err: fmt.Errorf("collect: %w", runErr)}
		}
		// Transport errors from pusher/tunnel are wrapped with "transport:" prefix.
		if isTransportError(runErr) {
			return &ExitError{Code: ExitTransport, Err: fmt.Errorf("collect: %w", runErr)}
		}
		// Fallback config/scope vs unexpected: scope missing is already ExitConfigScope via StateError,
		// but treat generic as Unexpected unless it looks like config.
		return &ExitError{Code: ExitUnexpected, Err: fmt.Errorf("collect: %w", runErr)}
	}
	if summary == nil {
		return &ExitError{Code: ExitUnexpected, Err: errors.New("collect: run produced no summary")}
	}
	// Check per-conversation auth first - global abort case would have been runErr, but be safe.
	for _, r := range summary.Conversations {
		if r.Err != nil && collector.IsAuthError(r.Err) {
			return &ExitError{Code: ExitAuth, Err: fmt.Errorf("collect: %w", r.Err)}
		}
	}
	// Per-conversation class aggregation (FR-015): when distinct
	// conversations fail with distinct classes in one run, transport (5)
	// outranks classifier (6). Each error is classified exclusively — the
	// classifier sentinel first, the transport substring heuristic only
	// otherwise — so a classifier failure whose text mentions a transport
	// needle still counts as the classifier class, and the aggregated
	// flags settle the precedence the doc comment states.
	hasTransport := false
	hasClassifier := false
	for _, r := range summary.Conversations {
		if r.Err != nil {
			if IsClassifierError(r.Err) {
				hasClassifier = true
			} else if isTransportError(r.Err) {
				hasTransport = true
			}
		}
	}
	if hasTransport {
		return &ExitError{Code: ExitTransport, Err: fmt.Errorf("collect: transport failure in one or more conversations")}
	}
	if hasClassifier {
		return &ExitError{Code: ExitClassifier, Err: fmt.Errorf("collect: classifier failure in one or more conversations")}
	}
	if allConversationsFailed(summary) {

		if summary.Err != nil {
			return &ExitError{Code: ExitConfigScope, Err: fmt.Errorf("collect: every conversation failed: %w", summary.Err)}
		}
		return &ExitError{Code: ExitConfigScope, Err: errors.New("collect: every conversation failed")}
	}
	// Partial success: at least one failed, at least one succeeded, and not covered above.
	if hasPartialFailure(summary) {
		return &ExitError{Code: ExitPartial, Err: errors.New("collect: partial success: at least one conversation failed")}
	}
	return nil
}

func isTransportError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	// Heuristic: push/tunnel errors contain these substrings. The
	// sentinel-first ordering that keeps a realistic classifier-down dial
	// error ("connection refused" — a needle below) in the classifier
	// class, in both the runErr branch and the per-conversation
	// aggregation, is pinned by
	// TestCollectExitError_ClassifierSentinelOutranksTransportNeedle and
	// TestCollectExitCode_ClassifierErrorWithTransportNeedleStillExitsSix:
	// reordering those checks fails those tests, not production alerting.
	for _, needle := range []string{"transport:", "push:", "tunnel:", "ingest", "connection refused", "server error", "batch too large"} {
		if containsFold(msg, needle) {
			return true
		}
	}
	return false
}

func containsFold(s, needle string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(needle))
}

func hasPartialFailure(summary *collector.RunSummary) bool {
	if summary == nil || len(summary.Conversations) == 0 {
		return false
	}
	failed := 0
	succeeded := 0
	for _, r := range summary.Conversations {
		if r.Err != nil {
			failed++
		} else {
			succeeded++
		}
	}
	return failed > 0 && succeeded > 0
}

func allConversationsFailed(summary *collector.RunSummary) bool {
	if len(summary.Conversations) == 0 {
		return false
	}
	for _, result := range summary.Conversations {
		if result.Err == nil {
			return false
		}
	}
	return true
}
