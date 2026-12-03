package rawrecord

import (
	"encoding/json"
	"strings"
	"testing"
)

// knownVectorInput is a Slack-shaped message serialized with unsorted keys
// and insignificant whitespace; knownVectorCanonical is the canonical form
// ContentHash must reduce it to before digesting. knownVectorDigest is the
// SHA-256 of those canonical bytes, reproducible with:
//
//	printf '%s' '{"text":"hello","ts":"1712345678.000100","type":"message","user":"U06DDJ2UH2M"}' | shasum -a 256
const (
	knownVectorInput     = `{ "user": "U06DDJ2UH2M", "type": "message", "ts": "1712345678.000100", "text": "hello" }`
	knownVectorCanonical = `{"text":"hello","ts":"1712345678.000100","type":"message","user":"U06DDJ2UH2M"}`
	knownVectorDigest    = "fc276e87891a45bbdf45c102105ed401ffb60a56fb673ff7fec1376a03c19268"
)

// TestContentHash_DeterministicForSameInput pins the re-observation
// property (spec requirement Content Hash): two runs over the same message
// object produce the same digest, and the digest is 64 lowercase
// hexadecimal characters — the shape MessageRecord.ContentSHA256 carries.
func TestContentHash_DeterministicForSameInput(t *testing.T) {
	msg := json.RawMessage(`{"type":"message","user":"U06DDJ2UH2M","text":"stable"}`)
	first, err := ContentHash(msg)
	if err != nil {
		t.Fatalf("ContentHash(first observation): %v", err)
	}
	second, err := ContentHash(msg)
	if err != nil {
		t.Fatalf("ContentHash(second observation): %v", err)
	}
	if first != second {
		t.Errorf("same input hashed to two digests: %q and %q", first, second)
	}
	if len(first) != 64 {
		t.Errorf("digest %q is %d characters, want 64", first, len(first))
	}
	for _, c := range first {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			t.Errorf("digest %q is not lowercase hexadecimal (offending character %q)", first, c)
			break
		}
	}
}

// TestContentHash_KnownSHA256Vector pins the whole canonicalization in one
// digest: the input arrives with unsorted keys and whitespace, and its hash
// must equal the independently computed SHA-256 of the sorted, compact
// canonical form — proving key sorting, whitespace removal, and the digest
// all behave as one deterministic pipeline.
func TestContentHash_KnownSHA256Vector(t *testing.T) {
	got, err := ContentHash(json.RawMessage(knownVectorInput))
	if err != nil {
		t.Fatalf("ContentHash(known vector input): %v", err)
	}
	if got != knownVectorDigest {
		t.Errorf("ContentHash(known vector) = %q, want the SHA-256 of %s (%q)", got, knownVectorCanonical, knownVectorDigest)
	}
}

// TestContentHash_CanonicalFormEquivalence pins which input differences are
// NOT content changes: key order at any depth, insignificant whitespace,
// and the escaped-versus-literal spelling of a string. Each pair must
// hash identically, because the canonical form erases exactly these
// differences (raw-jsonl-record-schema design decision 7).
func TestContentHash_CanonicalFormEquivalence(t *testing.T) {
	tests := []struct {
		name string
		a    string
		b    string
	}{
		{"TopLevelKeyOrder", `{"a":1,"b":2}`, `{"b":2,"a":1}`},
		{"NestedKeyOrder", `{"x":{"y":1,"z":2}}`, `{"x":{"z":2,"y":1}}`},
		{"InsignificantWhitespace", `{"a": 1, "b": 2}`, `{"a":1,"b":2}`},
		{"StringEscapeForm", `{"a":"<b>&"}`, `{"a":"\u003cb\u003e&"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hashA, err := ContentHash(json.RawMessage(tt.a))
			if err != nil {
				t.Fatalf("ContentHash(%s): %v", tt.a, err)
			}
			hashB, err := ContentHash(json.RawMessage(tt.b))
			if err != nil {
				t.Fatalf("ContentHash(%s): %v", tt.b, err)
			}
			if hashA != hashB {
				t.Errorf("canonically equal inputs hashed differently:\n%s -> %s\n%s -> %s", tt.a, hashA, tt.b, hashB)
			}
		})
	}
}

// TestContentHash_EditedContentChangesDigest pins the other half of the
// content-hash contract: any change to the observed message produces a
// different digest. Alongside a text edit and an added key, the array and
// number rows pin design decision 7's explicit rules — array order is
// content (reordering elements changes the digest) and numbers keep their
// exact lexical form (1 and 1.0 stay distinct).
func TestContentHash_EditedContentChangesDigest(t *testing.T) {
	tests := []struct {
		name     string
		original string
		edited   string
	}{
		{"TextEdited", `{"text":"hello","user":"U"}`, `{"text":"hello!","user":"U"}`},
		{"KeyAdded", `{"a":1}`, `{"a":1,"b":2}`},
		{"ArrayOrderChanged", `{"list":[1,2,3]}`, `{"list":[3,2,1]}`},
		{"NumberLexicalFormChanged", `{"n":1}`, `{"n":1.0}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original, err := ContentHash(json.RawMessage(tt.original))
			if err != nil {
				t.Fatalf("ContentHash(%s): %v", tt.original, err)
			}
			edited, err := ContentHash(json.RawMessage(tt.edited))
			if err != nil {
				t.Fatalf("ContentHash(%s): %v", tt.edited, err)
			}
			if original == edited {
				t.Errorf("edited content hashed to the same digest %q as the original", original)
			}
		})
	}
}

// TestContentHash_RejectsInvalidInput pins the rejection rules: nil and
// empty input, input with no JSON value at all, duplicate keys at any
// depth (decoding into a map would silently keep the last one, making the
// digest depend on map semantics), trailing data, malformed JSON, and the
// non-finite numbers JSON cannot represent. Every error carries the
// "rawrecord: content hash:" context prefix, and the duplicate-key errors
// name the offending key.
func TestContentHash_RejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name        string
		input       json.RawMessage
		wantInError string
	}{
		{"NilInput", nil, ""},
		{"EmptyInput", json.RawMessage{}, ""},
		{"WhitespaceOnly", json.RawMessage(" \t\n "), ""},
		{"DuplicateTopLevelKey", json.RawMessage(`{"a":1,"a":2}`), `duplicate object key "a"`},
		{"DuplicateNestedKey", json.RawMessage(`{"outer":{"a":1,"a":2}}`), `duplicate object key "a"`},
		{"TrailingData", json.RawMessage(`{"a":1} {"b":2}`), ""},
		{"TruncatedJSON", json.RawMessage(`{"a":`), ""},
		{"NaNNumber", json.RawMessage(`{"n":NaN}`), ""},
		{"InfinityNumber", json.RawMessage(`{"n":Infinity}`), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ContentHash(tt.input)
			if err == nil {
				t.Fatalf("ContentHash(%s) = %q, want an error", tt.input, got)
			}
			if got != "" {
				t.Errorf("ContentHash(%s) returned %q alongside its error, want no digest", tt.input, got)
			}
			if !strings.Contains(err.Error(), "rawrecord: content hash:") {
				t.Errorf("error %q is missing the rawrecord content hash context prefix", err)
			}
			if tt.wantInError != "" && !strings.Contains(err.Error(), tt.wantInError) {
				t.Errorf("error %q does not report %q", err, tt.wantInError)
			}
		})
	}
}

// TestDedupKey_Format pins the key's exact composition:
// conversation_id + "/" + ts + "/" + content_sha256, with the digest
// computed the way the collector computes it (design decision 9).
func TestDedupKey_Format(t *testing.T) {
	raw := mustMarshal(t, map[string]any{
		"type": "message",
		"user": fixtureUserID,
		"ts":   fixtureParentTS,
	})
	record := &MessageRecord{
		ConversationID: fixtureConversationID,
		TS:             fixtureParentTS,
		ContentSHA256:  mustContentHash(t, raw),
	}
	want := fixtureConversationID + "/" + fixtureParentTS + "/" + record.ContentSHA256
	if got := DedupKey(record); got != want {
		t.Errorf("DedupKey = %q, want %q", got, want)
	}
}

// TestDedupKey_SameContentYieldsSameKey pins the re-push property: two
// observations of the same unchanged message — serialized with different
// key order, since observations need not agree on serialization — produce
// the same digest and therefore the same key, so a re-push of unchanged
// content writes nothing.
func TestDedupKey_SameContentYieldsSameKey(t *testing.T) {
	firstObservation := json.RawMessage(`{"ts":"1712345678.000100","type":"message","user":"U06DDJ2UH2M"}`)
	secondObservation := json.RawMessage(`{"user":"U06DDJ2UH2M","type":"message","ts":"1712345678.000100"}`)

	first := &MessageRecord{
		ConversationID: fixtureConversationID,
		TS:             fixtureParentTS,
		ContentSHA256:  mustContentHash(t, firstObservation),
	}
	second := &MessageRecord{
		ConversationID: fixtureConversationID,
		TS:             fixtureParentTS,
		ContentSHA256:  mustContentHash(t, secondObservation),
	}
	if first.ContentSHA256 != second.ContentSHA256 {
		t.Fatalf("canonically equal observations hashed differently: %q vs %q", first.ContentSHA256, second.ContentSHA256)
	}
	if DedupKey(first) != DedupKey(second) {
		t.Errorf("same content produced different dedup keys: %q vs %q", DedupKey(first), DedupKey(second))
	}
}

// TestDedupKey_EditedContentChangesHashComponent pins the revision
// property: an edit changes the content digest and therefore the key, and
// the difference is confined to the content_sha256 component — the
// conversation_id/ts prefix stays fixed, which is what appends a new
// revision of the same message rather than an unrelated record.
func TestDedupKey_EditedContentChangesHashComponent(t *testing.T) {
	original := json.RawMessage(`{"text":"shipping the raw record contract","ts":"1712345678.000100","type":"message"}`)
	edited := json.RawMessage(`{"text":"shipping the raw record contract, revised","ts":"1712345678.000100","type":"message"}`)

	originalKey := DedupKey(&MessageRecord{
		ConversationID: fixtureConversationID,
		TS:             fixtureParentTS,
		ContentSHA256:  mustContentHash(t, original),
	})
	editedKey := DedupKey(&MessageRecord{
		ConversationID: fixtureConversationID,
		TS:             fixtureParentTS,
		ContentSHA256:  mustContentHash(t, edited),
	})

	prefix := fixtureConversationID + "/" + fixtureParentTS + "/"
	if originalKey == editedKey {
		t.Errorf("an edit must change the dedup key, but both are %q", originalKey)
	}
	for name, key := range map[string]string{"original": originalKey, "edited": editedKey} {
		if !strings.HasPrefix(key, prefix) {
			t.Errorf("%s key %q lost the conversation_id/ts prefix %q", name, key, prefix)
		}
	}
	if strings.TrimPrefix(originalKey, prefix) == strings.TrimPrefix(editedKey, prefix) {
		t.Errorf("the content_sha256 components of %q and %q are equal; only an unchanged digest could explain that", originalKey, editedKey)
	}
}

// TestDedupKey_NilRecordYieldsEmptyKey pins the documented nil behavior:
// no valid record can produce the empty key, because a valid record's
// conversation_id is never empty.
func TestDedupKey_NilRecordYieldsEmptyKey(t *testing.T) {
	if got := DedupKey(nil); got != "" {
		t.Errorf("DedupKey(nil) = %q, want the empty string", got)
	}
}
