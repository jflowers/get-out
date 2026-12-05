package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/jflowers/get-out/pkg/rawrecord"
)

// The write path's validation envelope (store-schema FR-004): every
// identifier the store accepts matches the rawrecord-safe charset, and
// every timestamp matches the rawrecord contract's canonical shape. The
// whole batch is validated — and its JSON columns encoded — before the
// transaction opens, so an unsafe value fails the batch before any SQL
// runs and persists nothing, the same all-or-nothing outcome a mid-batch
// SQL failure earns from the transaction rollback.
const (
	// idCharset is the charset of every Slack identifier the store stores:
	// rawrecord-safe uppercase alphanumerics, the same vocabulary the View
	// allowlist and read filters validate against (design decision 9), so
	// nothing the read path could not filter for can be written.
	idCharset = `^[A-Z0-9]+$`

	// canonicalTSShape is the rawrecord contract's ts pattern —
	// seconds.microseconds — whose canonical text form orders
	// lexicographically as chronologically (design decision 5). A
	// non-canonical ts would silently misorder ts-range queries, so it is
	// rejected at write (the design's TEXT-ts risk mitigation).
	canonicalTSShape = `^[0-9]+\.[0-9]+$`
)

// The compiled forms of the validation envelope. A compiled regexp is safe
// for concurrent use and never mutated here (CS-007).
var (
	idPattern = regexp.MustCompile(idCharset)
	tsPattern = regexp.MustCompile(canonicalTSShape)
)

// messageUpsertSQL resolves revisions at write time (store-schema FR-004):
// a record inserts, and on the (conversation_id, ts) conflict replaces the
// stored row if and only if the incoming collected_at is greater than or
// equal to the stored one. The >= (not >) is load-bearing: it reproduces
// the rawrecord contract's file-order tie-break, where the later-processed
// of two records with an identical collected_at supersedes. When the WHERE
// rejects an older revision the DO UPDATE branch — and with it the
// messages_au reindex trigger — never fires, leaving both row and FTS
// index untouched (FR-005's index-follows-row-replacement scenario). The
// row's id is never assigned, so an upsert preserves it and a deterministic
// insert order yields deterministic rowids (design decision 3, #29's
// rebuild-equality prerequisite).
const messageUpsertSQL = `INSERT INTO messages (
	team_id, conversation_id, ts, thread_ts, user_id, subtype, text,
	deleted, redacted, redaction_categories, edited, reactions, files,
	attachments, collected_at, collector_host, content_sha256
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (conversation_id, ts) DO UPDATE SET
	team_id = excluded.team_id,
	thread_ts = excluded.thread_ts,
	user_id = excluded.user_id,
	subtype = excluded.subtype,
	text = excluded.text,
	deleted = excluded.deleted,
	redacted = excluded.redacted,
	redaction_categories = excluded.redaction_categories,
	edited = excluded.edited,
	reactions = excluded.reactions,
	files = excluded.files,
	attachments = excluded.attachments,
	collected_at = excluded.collected_at,
	collector_host = excluded.collector_host,
	content_sha256 = excluded.content_sha256
WHERE excluded.collected_at >= messages.collected_at`

// conversationUpsertSQL upserts a conversation by id, last-write-wins
// (store-schema FR-006): a re-stored conversation replaces the stored name,
// type, and members wholesale.
const conversationUpsertSQL = `INSERT INTO conversations (id, name, type, members)
VALUES (?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
	name = excluded.name,
	type = excluded.type,
	members = excluded.members`

// userUpsertSQL upserts a user by id, last-write-wins (store-schema FR-006):
// a re-stored user replaces the stored display name, real name, and flags.
const userUpsertSQL = `INSERT INTO users (id, display_name, real_name, deleted, is_bot)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
	display_name = excluded.display_name,
	real_name = excluded.real_name,
	deleted = excluded.deleted,
	is_bot = excluded.is_bot`

// PutMessages stores a batch of raw message records as one transaction,
// all-or-nothing: either every record in the batch is applied or none is
// (store-schema FR-004). Each record upserts on (conversation_id, ts) with
// revision resolution — an incoming record replaces the stored row if and
// only if its collected_at is greater than or equal to the stored row's,
// the >= reproducing the rawrecord contract's file-order tie-break — and
// the FTS index follows through the schema's triggers (FR-005). Every
// record is validated first (identifier charset, canonical ts shape), so
// an unsafe value fails the batch before SQL runs. The raw blob is
// deliberately not stored (design decision 4): the raw JSONL tree remains
// the source of truth and the database a rebuildable cache. Callers with
// large rebuilds chunk them into repeated calls (#29). An empty batch is a
// no-op.
func (s *Store) PutMessages(records []rawrecord.MessageRecord) error {
	if len(records) == 0 {
		return nil
	}
	args := make([][]any, len(records))
	for i, record := range records {
		if err := validateMessageRecord(record); err != nil {
			return fmt.Errorf("put messages: record %d: %w", i, err)
		}
		rowArgs, err := messageArgs(record)
		if err != nil {
			return fmt.Errorf("put messages: record %d: %w", i, err)
		}
		args[i] = rowArgs
	}
	return s.runWriteTx("put messages", func(tx *sql.Tx) error {
		stmt, err := tx.Prepare(messageUpsertSQL)
		if err != nil {
			return fmt.Errorf("prepare message upsert: %w", err)
		}
		defer stmt.Close()
		for i, rowArgs := range args {
			if _, err := stmt.Exec(rowArgs...); err != nil {
				return fmt.Errorf("store record %d: %w", i, err)
			}
		}
		return nil
	})
}

// PutConversations stores a batch of conversations as one transaction,
// all-or-nothing, upserting by id with last-write-wins semantics
// (store-schema FR-006): a re-stored conversation replaces the stored name,
// type, and members wholesale. The conversation id and every member id are
// validated against the rawrecord-safe charset before SQL runs. An empty
// batch is a no-op.
func (s *Store) PutConversations(conversations []Conversation) error {
	if len(conversations) == 0 {
		return nil
	}
	args := make([][]any, len(conversations))
	for i, conversation := range conversations {
		if err := validateConversation(conversation); err != nil {
			return fmt.Errorf("put conversations: conversation %d: %w", i, err)
		}
		members, err := jsonArrayValue(conversation.Members)
		if err != nil {
			return fmt.Errorf("put conversations: conversation %d: encode members: %w", i, err)
		}
		args[i] = []any{conversation.ID, conversation.Name, string(conversation.Type), members}
	}
	return s.runWriteTx("put conversations", func(tx *sql.Tx) error {
		stmt, err := tx.Prepare(conversationUpsertSQL)
		if err != nil {
			return fmt.Errorf("prepare conversation upsert: %w", err)
		}
		defer stmt.Close()
		for i, rowArgs := range args {
			if _, err := stmt.Exec(rowArgs...); err != nil {
				return fmt.Errorf("store conversation %d: %w", i, err)
			}
		}
		return nil
	})
}

// PutUsers stores a batch of users as one transaction, all-or-nothing,
// upserting by id with last-write-wins semantics (store-schema FR-006): a
// re-stored user replaces the stored display name, real name, and flags.
// User ids are validated against the rawrecord-safe charset before SQL
// runs. An empty batch is a no-op.
func (s *Store) PutUsers(users []User) error {
	if len(users) == 0 {
		return nil
	}
	args := make([][]any, len(users))
	for i, user := range users {
		if err := validateUser(user); err != nil {
			return fmt.Errorf("put users: user %d: %w", i, err)
		}
		args[i] = []any{user.ID, user.DisplayName, user.RealName, user.Deleted, user.IsBot}
	}
	return s.runWriteTx("put users", func(tx *sql.Tx) error {
		stmt, err := tx.Prepare(userUpsertSQL)
		if err != nil {
			return fmt.Errorf("prepare user upsert: %w", err)
		}
		defer stmt.Close()
		for i, rowArgs := range args {
			if _, err := stmt.Exec(rowArgs...); err != nil {
				return fmt.Errorf("store user %d: %w", i, err)
			}
		}
		return nil
	})
}

// runWriteTx executes fn inside one database transaction on a writable
// store: either every statement fn issues commits together or none of them
// persists (store-schema FR-004's batch-atomicity rule). A store that is
// closed or read-only fails before any SQL runs, and a failure inside fn
// rolls the transaction back and returns the cause — and, if the rollback
// itself fails, both errors joined, because a silently un-rolled-back
// transaction would resurface far from its cause. After a successful
// commit the WAL sidecars are re-tightened (store-schema FR-008): a
// database restored as only the .db file opens without them, so a batch
// write may be where SQLite first creates them, at the filesystem's
// default mode — and that enforcement failure reports the mode gap, never
// a failed batch.
func (s *Store) runWriteTx(op string, fn func(tx *sql.Tx) error) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("%s: store is closed", op)
	}
	if !s.writable {
		return fmt.Errorf("%s: store is read-only", op)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("%s: begin transaction: %w", op, err)
	}
	if err := fn(tx); err != nil {
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			return errors.Join(
				fmt.Errorf("%s: %w", op, err),
				fmt.Errorf("%s: rollback: %w", op, rollbackErr),
			)
		}
		return fmt.Errorf("%s: %w", op, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%s: commit: %w", op, err)
	}
	// The batch is durable; the sidecars this commit may have created are
	// not yet owner-only. tightenSidecars wraps any failure with op, so
	// returning it directly reports the enforcement gap without implying
	// the batch rolled back.
	if err := tightenSidecars(op, s.path); err != nil {
		return err
	}
	return nil
}

// validateMessageRecord checks record against the write path's validation
// envelope: every identifier matches idCharset and every timestamp matches
// canonicalTSShape, so unsafe values fail before SQL runs (store-schema
// FR-004). The error names the offending field and value.
func validateMessageRecord(record rawrecord.MessageRecord) error {
	if !idPattern.MatchString(record.TeamID) {
		return fmt.Errorf("team_id %q does not match %s", record.TeamID, idCharset)
	}
	if !idPattern.MatchString(record.ConversationID) {
		return fmt.Errorf("conversation_id %q does not match %s", record.ConversationID, idCharset)
	}
	if !tsPattern.MatchString(record.TS) {
		return fmt.Errorf("ts %q does not match %s", record.TS, canonicalTSShape)
	}
	if record.ThreadTS != nil && !tsPattern.MatchString(*record.ThreadTS) {
		return fmt.Errorf("thread_ts %q does not match %s", *record.ThreadTS, canonicalTSShape)
	}
	if record.User != nil && !idPattern.MatchString(*record.User) {
		return fmt.Errorf("user %q does not match %s", *record.User, idCharset)
	}
	return nil
}

// validateConversation checks conversation against the write path's
// validation envelope: the conversation id and every member id match
// idCharset, so unsafe values fail before SQL runs.
func validateConversation(conversation Conversation) error {
	if !idPattern.MatchString(conversation.ID) {
		return fmt.Errorf("conversation id %q does not match %s", conversation.ID, idCharset)
	}
	for i, member := range conversation.Members {
		if !idPattern.MatchString(member) {
			return fmt.Errorf("member %d %q does not match %s", i, member, idCharset)
		}
	}
	return nil
}

// validateUser checks user against the write path's validation envelope:
// the user id matches idCharset, so unsafe values fail before SQL runs.
func validateUser(user User) error {
	if !idPattern.MatchString(user.ID) {
		return fmt.Errorf("user id %q does not match %s", user.ID, idCharset)
	}
	return nil
}

// messageArgs renders record as the bind arguments of messageUpsertSQL, in
// column order. JSON columns are encoded here rather than in SQL so a
// record that cannot encode fails the batch before the transaction opens.
// The raw blob is skipped deliberately (design decision 4).
func messageArgs(record rawrecord.MessageRecord) ([]any, error) {
	categories, err := jsonArrayValue(record.Redaction.Categories)
	if err != nil {
		return nil, fmt.Errorf("encode redaction_categories: %w", err)
	}
	reactions, err := jsonArrayValue(record.Reactions)
	if err != nil {
		return nil, fmt.Errorf("encode reactions: %w", err)
	}
	files, err := jsonArrayValue(record.Files)
	if err != nil {
		return nil, fmt.Errorf("encode files: %w", err)
	}
	attachments, err := jsonArrayValue(record.Attachments)
	if err != nil {
		return nil, fmt.Errorf("encode attachments: %w", err)
	}
	// edited is nullable JSON: a nil pointer binds as SQL NULL, keeping SQL
	// NULL and JSON null distinct, so the read side can tell "never edited"
	// from "edited with an empty object".
	var edited any
	if record.Edited != nil {
		data, err := json.Marshal(record.Edited)
		if err != nil {
			return nil, fmt.Errorf("encode edited: %w", err)
		}
		edited = string(data)
	}
	return []any{
		record.TeamID,
		record.ConversationID,
		record.TS,
		nullableString(record.ThreadTS),
		nullableString(record.User),
		nullableString(record.Subtype),
		nullableString(record.Text),
		record.Deleted,
		record.Redaction.Redacted,
		categories,
		edited,
		reactions,
		files,
		attachments,
		record.CollectedAt,
		record.CollectorHost,
		record.ContentSHA256,
	}, nil
}

// nullableString renders a nullable record field as a bind argument: nil
// binds as SQL NULL and a present value as its text. The explicit
// conversion keeps SQL NULL distinct from the empty string and never
// depends on a driver's typed-nil pointer handling.
func nullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

// jsonArrayValue encodes slice as the value of a JSON-array column,
// normalizing a nil or empty slice to [] — never null — the rawrecord wire
// contract's rule for absent arrays, which keeps the NOT NULL JSON columns
// free of the four-byte text null.
func jsonArrayValue[E any](slice []E) (any, error) {
	if len(slice) == 0 {
		return "[]", nil
	}
	data, err := json.Marshal(slice)
	if err != nil {
		return nil, fmt.Errorf("marshal JSON array: %w", err)
	}
	return string(data), nil
}
