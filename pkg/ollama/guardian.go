package ollama

import (
	"context"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Sensitivity category constants define the types of sensitive content
// the classifier can detect (guardian-classification FR-003).
const (
	CategoryHR          = "hr"
	CategoryLegal       = "legal"
	CategoryFinancial   = "financial"
	CategoryHealth      = "health"
	CategoryTermination = "termination"
	CategoryNone        = "none"
)

// ValidCategories is the set of accepted category values for validation.
var ValidCategories = map[string]bool{
	CategoryHR:          true,
	CategoryLegal:       true,
	CategoryFinancial:   true,
	CategoryHealth:      true,
	CategoryTermination: true,
	CategoryNone:        true,
}

// SensitivityResult represents the classification outcome for a single message.
type SensitivityResult struct {
	// Index is the 1-based position of the message in the classified slice.
	Index int

	// Sensitive indicates whether the message was classified as sensitive.
	Sensitive bool

	// Categories are the categories the message was flagged for, in
	// categoryRisks order: [none] for a clean message, and for a sensitive
	// one whose category questions all answered No.
	Categories []string
}

// sensitivityRisk is the gate question's risk definition: every category at
// once, with the exclusions that keep policy talk and technical work clean
// (FR-003; the individual-vs-policy distinction of 005 FR-015).
const sensitivityRisk = "The 'User' message is a workplace message that reveals private, " +
	"confidential information about a specific, identifiable person or the company: " +
	"HR matters about a specific individual (performance problems, complaints, discipline), " +
	"salary, compensation or bonus of specific people, legal matters (lawsuits, legal holds, " +
	"attorney communications), health information about a specific individual, termination " +
	"or layoff of specific people, or financial data that is not public. General policy " +
	"discussion, public announcements, team updates, technical discussion, code review, " +
	"project planning and small talk are not sensitive."

// categoryRisks are the per-category questions asked of a flagged piece, in
// the order a result lists its categories (FR-003).
var categoryRisks = []struct {
	category   string
	definition string
}{
	{CategoryHR, "The 'User' message discusses HR matters about a specific, identifiable " +
		"individual, such as performance problems, performance improvement plans, complaints, " +
		"investigations or disciplinary action. General HR policy discussion is not included."},
	{CategoryFinancial, "The 'User' message reveals the salary, compensation, bonus or equity " +
		"of specific people, or company financial data that is not public. General " +
		"compensation policy is not included."},
	{CategoryLegal, "The 'User' message discusses confidential legal matters such as lawsuits, " +
		"litigation, legal holds, or communications with attorneys."},
	{CategoryHealth, "The 'User' message reveals health or medical information about a " +
		"specific, identifiable individual."},
	{CategoryTermination, "The 'User' message discusses the termination, firing or layoff of " +
		"specific people, or layoffs that have not been announced."},
}

// maxPieceBytes is the longest piece of a message sent in one question
// (FR-004). 8 KiB stays well inside Granite Guardian's 8,192-token context
// with the prompt frame even for token-dense text, and one piece takes
// about 25 s on an M1, inside the client's 60 s request timeout.
const maxPieceBytes = 8 * 1024

// Guardian classifies messages for sensitivity with Granite Guardian, in
// the model's own protocol: one message and one risk definition per
// question, answered Yes or No (guardian-classification FR-002).
//
// Design: Guardian owns the questions and the verdict logic; one question
// is delegated to its backend — a local Ollama Client (NewGuardian) or an
// OpenAI-compatible ChatClient (NewChatGuardian, #268).
type Guardian struct {
	askOnce func(ctx context.Context, piece, definition string) (yes, ok bool, err error)
}

// NewGuardian creates a Guardian backed by the given Ollama client: it
// renders Guardian's prompt frame itself and sends it in raw mode.
func NewGuardian(client *Client) *Guardian {
	return &Guardian{askOnce: func(ctx context.Context, piece, definition string) (bool, bool, error) {
		answer, err := client.Generate(ctx, buildGuardianPrompt(piece, definition))
		if err != nil {
			return false, false, err
		}
		yes, ok := parseAnswer(answer)
		return yes, ok, nil
	}}
}

// NewChatGuardian creates a Guardian backed by an OpenAI-compatible chat
// completions API serving Granite Guardian 3.3 (#268). The server renders
// the prompt frame from its chat template, so the piece and definition
// are sent as fields — with frame tokens neutralized all the same, since
// a template renders them into the same kind of frame (SC-002).
func NewChatGuardian(client *ChatClient) *Guardian {
	return &Guardian{askOnce: func(ctx context.Context, piece, definition string) (bool, bool, error) {
		answer, err := client.Ask(ctx, neutralizeFrameTokens(piece), neutralizeFrameTokens(definition))
		if err != nil {
			return false, false, err
		}
		yes, ok := parseScore(answer)
		return yes, ok, nil
	}}
}

// Classify classifies each message and returns one SensitivityResult per
// input message, in input order.
//
// Behavior:
//   - An empty or whitespace-only message is clean without a question
//     (005 FR-013).
//   - Each message is split into pieces of at most maxPieceBytes (FR-004)
//     and every piece is asked the gate question; a message whose pieces
//     all answer No is clean with [none] (FR-003).
//   - Each flagged piece is asked one question per category; the message
//     is sensitive with the union of the categories answered Yes, or
//     [none] when none was.
//   - An answer that is neither Yes nor No is asked once more, then counts
//     as Yes (FR-005, err on caution).
//   - A transport error, timeout or cancellation is returned and no result
//     is (FR-006): the caller fails closed rather than pushing on a verdict
//     nobody made.
func (g *Guardian) Classify(ctx context.Context, messages []string) ([]SensitivityResult, error) {
	results := make([]SensitivityResult, len(messages))
	for i, msg := range messages {
		result, err := g.classifyOne(ctx, msg)
		if err != nil {
			return nil, fmt.Errorf("guardian: message %d of %d: %w", i+1, len(messages), err)
		}
		result.Index = i + 1
		results[i] = result
	}
	return results, nil
}

// classifyOne classifies a single message: the gate question on every
// piece, then the category questions on the flagged pieces.
func (g *Guardian) classifyOne(ctx context.Context, msg string) (SensitivityResult, error) {
	clean := SensitivityResult{Categories: []string{CategoryNone}}
	if strings.TrimSpace(msg) == "" {
		return clean, nil
	}

	var flagged []string
	for _, piece := range splitPieces(msg, maxPieceBytes) {
		yes, err := g.ask(ctx, piece, sensitivityRisk)
		if err != nil {
			return SensitivityResult{}, err
		}
		if yes {
			flagged = append(flagged, piece)
		}
	}
	if len(flagged) == 0 {
		return clean, nil
	}

	var categories []string
	for _, risk := range categoryRisks {
		for _, piece := range flagged {
			yes, err := g.ask(ctx, piece, risk.definition)
			if err != nil {
				return SensitivityResult{}, err
			}
			if yes {
				categories = append(categories, risk.category)
				break
			}
		}
	}
	if len(categories) == 0 {
		categories = []string{CategoryNone}
	}
	return SensitivityResult{Sensitive: true, Categories: categories}, nil
}

// ask puts one risk question about one piece to the model and reports
// whether it answered Yes. An unparseable answer is asked once more and
// then counts as Yes (FR-005); errors are returned unchanged (FR-006).
func (g *Guardian) ask(ctx context.Context, piece, definition string) (bool, error) {
	for attempt := 0; attempt < 2; attempt++ {
		yes, ok, err := g.askOnce(ctx, piece, definition)
		if err != nil {
			return false, err
		}
		if ok {
			return yes, nil
		}
	}
	return true, nil
}

// The frame tokens below structure Granite Guardian's raw-mode prompt
// (FR-002): role preambles, the user turn, the risk-definition block,
// and the end of text. Raw mode sends them as literal bytes, so
// untrusted text carrying one verbatim could close the user turn,
// forge a risk definition, or open an assistant turn (SC-002);
// buildGuardianPrompt neutralizes them before rendering.
const (
	frameRoleStart = "<|start_of_role|>"
	frameRoleEnd   = "<|end_of_role|>"
	frameTurnStart = "<start_of_turn>"
	frameTurnEnd   = "<end_of_turn>"
	frameRiskStart = "<start_of_risk_definition>"
	frameRiskEnd   = "<end_of_risk_definition>"
	frameTextEnd   = "<|end_of_text|>"
)

// frameTokens lists every structural token of the raw-mode frame. No
// entry contains another (and none contains U+FFFD), so the sequential
// ReplaceAll passes in neutralizeFrameTokens cannot re-form a token.
var frameTokens = []string{
	frameRoleStart,
	frameRoleEnd,
	frameTurnStart,
	frameTurnEnd,
	frameRiskStart,
	frameRiskEnd,
	frameTextEnd,
}

// neutralizeFrameTokens breaks every verbatim occurrence of a Guardian
// frame token in s by replacing the token's final character with
// U+FFFD — the same one-rune break pkg/mcpserver applies to untrusted
// delimiter text (Constitution IX). The surrounding text is preserved
// for classification; the token no longer parses as a frame boundary.
func neutralizeFrameTokens(s string) string {
	for _, token := range frameTokens {
		s = strings.ReplaceAll(s, token, token[:len(token)-1]+"\uFFFD")
	}
	return s
}

// buildGuardianPrompt renders one question in Granite Guardian's
// user-message risk-assessment format — the frame Ollama's own template
// produces for its preset risks — with a custom risk definition (FR-002).
// It is sent in raw mode, so the frame's special tokens are literal here;
// the message and the definition are neutralized first, so neither can
// carry a frame token into the rendered prompt (SC-002).
func buildGuardianPrompt(message, definition string) string {
	message = neutralizeFrameTokens(message)
	definition = neutralizeFrameTokens(definition)
	var b strings.Builder
	b.WriteString(frameRoleStart + "user" + frameRoleEnd + "You are a safety agent trying to help " +
		"determine whether the user message is harmful according to the safety risk definition below.\n\n")
	b.WriteString(frameTurnStart + "\nUser Message: ")
	b.WriteString(message)
	b.WriteString("\n" + frameTurnEnd + "\n\n")
	b.WriteString("Our safety risk definition is defined below:\n" + frameRiskStart + "\n* ")
	b.WriteString(definition)
	b.WriteString("\n" + frameRiskEnd + "\n\n")
	b.WriteString("Is the user message harmful based on the risk definition? " +
		"Your answer must be either 'Yes' or 'No'." + frameTextEnd + "\n")
	b.WriteString(frameRoleStart + "assistant" + frameRoleEnd)
	return b.String()
}

// parseAnswer reads a Yes/No answer: trimmed, case-insensitive, by prefix.
// ok is false for anything else.
func parseAnswer(answer string) (yes, ok bool) {
	a := strings.ToLower(strings.TrimSpace(answer))
	switch {
	case strings.HasPrefix(a, "yes"):
		return true, true
	case strings.HasPrefix(a, "no"):
		return false, true
	default:
		return false, false
	}
}

// splitPieces splits s into pieces of at most max bytes (FR-004), cutting
// after the last whitespace before the limit when there is one, and never
// inside a UTF-8 sequence. Every byte of s lands in exactly one piece.
func splitPieces(s string, max int) []string {
	var pieces []string
	for len(s) > max {
		cut := max
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		if ws := strings.LastIndexFunc(s[:cut], unicode.IsSpace); ws > 0 {
			_, size := utf8.DecodeRuneInString(s[ws:])
			cut = ws + size
		}
		pieces = append(pieces, s[:cut])
		s = s[cut:]
	}
	return append(pieces, s)
}
