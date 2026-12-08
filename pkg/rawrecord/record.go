package rawrecord

import (
	"encoding/json"
	"fmt"

	"github.com/jflowers/get-out/pkg/slackapi"
)

// SchemaVersion is the version of the raw record contract defined by this
// package. Every record carries it as schema_version, and Validate accepts
// only this version; future versions MUST bump the field and ship a new
// schema rather than mutating version 1 semantics.
const SchemaVersion = 1

// Sensitivity category constants enumerate the values a redaction may carry
// in RedactionInfo.Categories. They match the classifier's categories by
// value (pkg/ollama), but this package does not import the classifier: the
// record contract stays standalone so consumers can adopt it without the
// Ollama dependency (raw-jsonl-record-schema design decision 1).
const (
	CategoryHR          = "hr"
	CategoryLegal       = "legal"
	CategoryFinancial   = "financial"
	CategoryHealth      = "health"
	CategoryTermination = "termination"
	CategoryNone        = "none"
)

// ValidCategories is the set of accepted redaction category values for
// validation. It is a read-only lookup table; callers MUST NOT mutate it.
var ValidCategories = map[string]bool{
	CategoryHR:          true,
	CategoryLegal:       true,
	CategoryFinancial:   true,
	CategoryHealth:      true,
	CategoryTermination: true,
	CategoryNone:        true,
}

// Reaction is an emoji reaction on a Slack message. It is an alias for the
// slackapi type so the Slack wire shape is defined exactly once
// (raw-jsonl-record-schema design decision 1).
type Reaction = slackapi.Reaction

// File is the metadata of a file uploaded to Slack: identifiers, name,
// mimetype, size, and URLs. It is an alias for the slackapi type; records
// carry file metadata only, never file bodies or content.
type File = slackapi.File

// Attachment is a rich Slack attachment such as a link unfurl. It is an
// alias for the slackapi type so the Slack wire shape is defined exactly
// once.
type Attachment = slackapi.Attachment

// Edited is the edit metadata of a Slack message. It is an alias for the
// slackapi type so the Slack wire shape is defined exactly once.
type Edited = slackapi.Edited

// RedactionInfo describes the redaction applied to a recorded message. It
// is the value of MessageRecord.Redaction; the object is always present on
// the wire — an unredacted record expresses itself with Redacted false and
// empty Categories, not by omitting keys.
type RedactionInfo struct {
	// Redacted reports whether sensitive text was removed from this
	// record. When true, Text holds the redaction placeholder and Raw has
	// its sensitive text fields stripped; when false, Text and Raw hold
	// the message as observed and Categories MUST be empty.
	Redacted bool `json:"redacted"`

	// Categories lists the sensitivity categories that triggered the
	// redaction. Each entry MUST be one of the ValidCategories values; a
	// fail-safe redaction with no category records CategoryNone.
	Categories []string `json:"categories"`

	// Classifier is the identifier of the model that classified the
	// message, for example "granite3-guardian:8b".
	Classifier string `json:"classifier"`

	// ClassifiedAt is the RFC 3339 timestamp at which the message was
	// classified.
	ClassifiedAt string `json:"classified_at"`
}

// MarshalJSON implements json.Marshaler for RedactionInfo so the redaction
// block always carries all four of its keys with categories as an array:
// nil Categories serializes as [], never null, because the redaction
// object is always present on the wire — an unredacted record expresses
// itself with Redacted false and empty Categories, not a missing or null
// one. Normalization happens on a shallow copy, so marshaling never
// mutates the receiver.
func (ri RedactionInfo) MarshalJSON() ([]byte, error) {
	// The alias type has RedactionInfo's fields but not its MarshalJSON
	// method, so json.Marshal uses the default struct encoding instead of
	// recursing into this method (raw-jsonl-record-schema design
	// decision 2).
	type redactionInfo RedactionInfo

	normalized := redactionInfo(ri)
	if normalized.Categories == nil {
		normalized.Categories = []string{}
	}
	data, err := json.Marshal(normalized)
	if err != nil {
		return nil, fmt.Errorf("rawrecord: marshal redaction info: %w", err)
	}
	return data, nil
}

// MessageRecord is one raw JSONL record: the unit of the v2
// collector-to-archive contract. A record is a single JSON object
// serialized on one line, and every record carries the complete version 1
// key set — all eighteen keys are always present on the wire. Absent
// nullable values MUST serialize as JSON null and absent arrays as [],
// never null, so every line is self-describing for log-style consumers.
//
// Nullable fields are pointers so they emit null rather than zero values;
// no field carries omitempty (raw-jsonl-record-schema design decision 2).
type MessageRecord struct {
	// SchemaVersion is the record contract version; version 1 is defined
	// by this package and is the only version Validate accepts.
	SchemaVersion int `json:"schema_version"`

	// TeamID is the Slack workspace identifier, matching ^[A-Z0-9]+$.
	TeamID string `json:"team_id"`

	// ConversationID is the Slack conversation identifier, matching
	// ^[A-Z0-9]+$.
	ConversationID string `json:"conversation_id"`

	// TS is the message's own Slack timestamp — seconds.microseconds
	// since the Unix epoch, UTC — matching ^[0-9]+\.[0-9]+$. Edits and
	// deletes append new records carrying the same TS.
	TS string `json:"ts"`

	// ThreadTS is the parent message's TS for thread replies, and null
	// for top-level messages.
	ThreadTS *string `json:"thread_ts"`

	// User is the Slack user ID of the message author. The pointer lets
	// a record under construction carry null (bot messages identify
	// themselves by bot_id with no user); the version 1 contract requires
	// a non-empty user on complete records.
	User *string `json:"user"`

	// Subtype is the Slack message subtype (for example message_changed,
	// message_deleted), or null for normal messages.
	Subtype *string `json:"subtype"`

	// Text is the post-redaction message text: when the message was
	// redacted it holds the placeholder produced by the redaction policy,
	// otherwise the text as observed. It is null when the source message
	// carries no text.
	Text *string `json:"text"`

	// Deleted marks a tombstone: the collected deletion of a previously
	// stored message. Readers resolve tombstones from this flag without
	// interpreting Slack subtypes.
	Deleted bool `json:"deleted"`

	// Redaction describes the redaction applied to this message.
	Redaction RedactionInfo `json:"redaction"`

	// Edited is the Slack edit metadata, or null for never-edited
	// messages.
	Edited *Edited `json:"edited"`

	// Reactions are the emoji reactions on the message.
	Reactions []Reaction `json:"reactions"`

	// Files are the metadata of the files attached to the message —
	// never file bodies or content.
	Files []File `json:"files"`

	// Attachments are the message's rich attachments, such as link
	// unfurls.
	Attachments []Attachment `json:"attachments"`

	// CollectedAt is the RFC 3339 UTC timestamp at which the collector
	// observed the message. The record with the greatest CollectedAt for
	// a (ConversationID, TS) pair is the message's current state.
	CollectedAt string `json:"collected_at"`

	// CollectorHost identifies the machine that collected the message.
	CollectorHost string `json:"collector_host"`

	// ContentSHA256 is the lowercase hexadecimal SHA-256 digest of the
	// pre-redaction Slack message object serialized as canonical JSON,
	// computed on the collector before redaction is applied. It backs
	// content integrity checks and the deduplication key.
	ContentSHA256 string `json:"content_sha256"`

	// Raw is the original Slack message object as observed by the
	// collector, with sensitive text fields removed when the message was
	// redacted; structure and IDs are always preserved.
	Raw json.RawMessage `json:"raw"`
}

// MarshalJSON implements json.Marshaler for MessageRecord, guaranteeing the
// version 1 wire contract (raw-jsonl-record-schema design decision 2): all
// eighteen keys are always present, absent nullable values serialize as
// JSON null — the pointer fields already do this — and absent arrays
// serialize as [], never null, which is what encoding/json would emit for
// a nil slice. Normalization happens on a shallow copy of the record, so
// marshaling never mutates the receiver and is safe for concurrent use.
// The Redaction field is normalized by RedactionInfo's own MarshalJSON.
//
// UnmarshalJSON is deliberately not implemented: encoding/json already
// reads every version 1 key symmetrically (JSON null leaves the pointer
// fields nil, and [] decodes to an empty slice), and key presence is a
// writer-side contract enforced by Validate against the embedded schema
// rather than by the decoder.
func (r MessageRecord) MarshalJSON() ([]byte, error) {
	// The alias type has MessageRecord's fields but not its MarshalJSON
	// method, so json.Marshal uses the default struct encoding instead of
	// recursing into this method.
	type messageRecord MessageRecord

	normalized := messageRecord(r)
	if normalized.Reactions == nil {
		normalized.Reactions = []Reaction{}
	}
	if normalized.Files == nil {
		normalized.Files = []File{}
	}
	if normalized.Attachments == nil {
		normalized.Attachments = []Attachment{}
	}
	data, err := json.Marshal(normalized)
	if err != nil {
		return nil, fmt.Errorf("rawrecord: marshal message record: %w", err)
	}
	return data, nil
}
