package rawrecord

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// redactedMessage is a raw Slack message object carrying every sensitive
// field the stripping contract enumerates, plus the identifiers and
// metadata that must survive stripping.
const redactedMessage = `{
	"type": "message",
	"user": "U06DDJ2UH2M",
	"text": "quarterly numbers are down",
	"ts": "1712345678.000100",
	"blocks": [
		{
			"type": "section",
			"text": {"type": "mrkdwn", "text": "quarterly numbers are *down*"},
			"fields": [{"title": "Field", "value": "sensitive field value", "short": false}]
		},
		{
			"type": "rich_text",
			"elements": [
				{
					"type": "rich_text_section",
					"elements": [{"type": "text", "text": "sensitive section text"}]
				}
			]
		}
	],
	"attachments": [
		{
			"id": 1,
			"color": "36a64f",
			"fallback": "sensitive fallback text",
			"pretext": "sensitive pretext",
			"title": "sensitive title",
			"title_link": "https://example.com/doc",
			"text": "sensitive attachment text",
			"fields": [{"title": "Priority", "value": "sensitive attachment field", "short": false}]
		}
	],
	"files": [
		{
			"id": "F08ABCD1234",
			"created": 1712345678,
			"name": "sensitive-filename.pdf",
			"title": "sensitive file title",
			"mimetype": "application/pdf",
			"filetype": "pdf",
			"size": 1234567890123456789,
			"user": "U06DDJ2UH2M"
		}
	]
}`

// decodeObject decodes JSON object bytes as a tree with numbers kept in
// their lexical form (matching StripRaw's encoding), failing the test on
// any decode error.
func decodeObject(t *testing.T, data json.RawMessage) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	return root
}

func TestStripRaw_RemovesSensitiveTextFields(t *testing.T) {
	stripped, err := StripRaw(json.RawMessage(redactedMessage))
	if err != nil {
		t.Fatalf("StripRaw: %v", err)
	}
	obj := decodeObject(t, stripped)

	// Top-level text is removed; identity fields survive.
	if _, ok := obj["text"]; ok {
		t.Errorf("top-level text was not stripped: %s", stripped)
	}
	for key, want := range map[string]any{
		"type": "message",
		"user": "U06DDJ2UH2M",
		"ts":   "1712345678.000100",
	} {
		if got := obj[key]; got != want {
			t.Errorf("raw.%s = %v, want %v", key, got, want)
		}
	}

	// Section block: composition text stripped, structure and fields kept.
	blocks := obj["blocks"].([]any)
	section := blocks[0].(map[string]any)
	sectionText := section["text"].(map[string]any)
	if _, ok := sectionText["text"]; ok {
		t.Errorf("blocks[].text.text was not stripped: %s", stripped)
	}
	if sectionText["type"] != "mrkdwn" {
		t.Errorf("blocks[].text.type = %v, want mrkdwn", sectionText["type"])
	}
	sectionField := section["fields"].([]any)[0].(map[string]any)
	if _, ok := sectionField["value"]; ok {
		t.Errorf("blocks[].fields[].value was not stripped: %s", stripped)
	}
	if sectionField["title"] != "Field" {
		t.Errorf("blocks[].fields[].title = %v, want Field", sectionField["title"])
	}

	// Rich text block: nested elements' text stripped at any depth.
	rich := blocks[1].(map[string]any)
	richSection := rich["elements"].([]any)[0].(map[string]any)
	richPart := richSection["elements"].([]any)[0].(map[string]any)
	if _, ok := richPart["text"]; ok {
		t.Errorf("blocks[].elements[].elements[].text was not stripped: %s", stripped)
	}
	if richPart["type"] != "text" {
		t.Errorf("nested element type = %v, want text", richPart["type"])
	}

	// Attachment: text-bearing fields stripped, identifiers and links kept.
	attachment := obj["attachments"].([]any)[0].(map[string]any)
	for _, key := range []string{"text", "fallback", "pretext", "title"} {
		if _, ok := attachment[key]; ok {
			t.Errorf("attachments[].%s was not stripped: %s", key, stripped)
		}
	}
	if attachment["id"] != json.Number("1") {
		t.Errorf("attachments[].id = %v, want 1", attachment["id"])
	}
	if attachment["color"] != "36a64f" {
		t.Errorf("attachments[].color = %v, want 36a64f", attachment["color"])
	}
	if attachment["title_link"] != "https://example.com/doc" {
		t.Errorf("attachments[].title_link = %v, want https://example.com/doc", attachment["title_link"])
	}
	attachmentField := attachment["fields"].([]any)[0].(map[string]any)
	if _, ok := attachmentField["value"]; ok {
		t.Errorf("attachments[].fields[].value was not stripped: %s", stripped)
	}

	// File: name and title stripped; IDs, metadata, and exact numbers kept.
	file := obj["files"].([]any)[0].(map[string]any)
	for _, key := range []string{"name", "title"} {
		if _, ok := file[key]; ok {
			t.Errorf("files[].%s was not stripped: %s", key, stripped)
		}
	}
	if file["id"] != "F08ABCD1234" {
		t.Errorf("files[].id = %v, want F08ABCD1234", file["id"])
	}
	if file["mimetype"] != "application/pdf" {
		t.Errorf("files[].mimetype = %v, want application/pdf", file["mimetype"])
	}
	// 1234567890123456789 exceeds float64's exact integer range, so the
	// exact lexical form proves numbers were not routed through float64.
	if file["size"] != json.Number("1234567890123456789") {
		t.Errorf("files[].size = %v, want 1234567890123456789 in exact lexical form", file["size"])
	}
	if file["created"] != json.Number("1712345678") {
		t.Errorf("files[].created = %v, want 1712345678", file["created"])
	}
}

func TestStripRaw_StripsBlocksNestedInAttachments(t *testing.T) {
	input := json.RawMessage(`{
		"text": "top level",
		"attachments": [
			{"id": 1, "blocks": [{"type": "section", "text": {"type": "mrkdwn", "text": "nested block text"}}]}
		]
	}`)
	stripped, err := StripRaw(input)
	if err != nil {
		t.Fatalf("StripRaw: %v", err)
	}
	obj := decodeObject(t, stripped)
	attachment := obj["attachments"].([]any)[0].(map[string]any)
	block := attachment["blocks"].([]any)[0].(map[string]any)
	if _, ok := block["text"].(map[string]any)["text"]; ok {
		t.Errorf("blocks nested in attachments were not stripped: %s", stripped)
	}
	if block["type"] != "section" {
		t.Errorf("nested block type = %v, want section", block["type"])
	}
}

func TestStripRaw_PreservesNonSensitiveContent(t *testing.T) {
	input := json.RawMessage(`{"type":"message","user":"U06DDJ2UH2M","ts":"1712345678.000100","reply_count":3,"bot_id":"B08ABCD1234","edited":{"user":"U06DDJ2UH2M","ts":"1712345678.000200"},"metadata":{"nested":{"keep":"me"}}}`)
	stripped, err := StripRaw(input)
	if err != nil {
		t.Fatalf("StripRaw: %v", err)
	}
	obj := decodeObject(t, stripped)
	if obj["reply_count"] != json.Number("3") {
		t.Errorf("raw.reply_count = %v, want 3", obj["reply_count"])
	}
	if obj["bot_id"] != "B08ABCD1234" {
		t.Errorf("raw.bot_id = %v, want B08ABCD1234", obj["bot_id"])
	}
	edited := obj["edited"].(map[string]any)
	if edited["user"] != "U06DDJ2UH2M" || edited["ts"] != "1712345678.000200" {
		t.Errorf("raw.edited = %v, want the edit metadata unchanged", edited)
	}
	metadata := obj["metadata"].(map[string]any)["nested"].(map[string]any)
	if metadata["keep"] != "me" {
		t.Errorf("raw.metadata.nested.keep = %v, want me", metadata["keep"])
	}
}

func TestStripRaw_NilEmptyAndNullInputPassThrough(t *testing.T) {
	cases := []struct {
		name string
		in   json.RawMessage
		want string
	}{
		{name: "nil input", in: nil, want: ""},
		{name: "empty input", in: json.RawMessage{}, want: ""},
		{name: "null input", in: json.RawMessage("null"), want: "null"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := StripRaw(tc.in)
			if err != nil {
				t.Fatalf("StripRaw(%s): %v", tc.in, err)
			}
			if string(got) != tc.want {
				t.Errorf("StripRaw(%s) = %s, want %s", tc.in, got, tc.want)
			}
		})
	}
}

func TestStripRaw_InvalidInputReturnsError(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{name: "not JSON", in: `not json`},
		{name: "JSON string", in: `"message"`},
		{name: "JSON number", in: `42`},
		{name: "JSON array", in: `[{"text": "x"}]`},
		{name: "truncated object", in: `{"text":`},
		{name: "trailing value", in: `{"text": "x"} {"text": "y"}`},
		{name: "trailing garbage", in: `{"text": "x"} garbage`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := StripRaw(json.RawMessage(tc.in))
			if err == nil {
				t.Fatalf("StripRaw(%s) = %s, want error", tc.in, got)
			}
			if !strings.Contains(err.Error(), "rawrecord: strip raw") {
				t.Errorf("error %q is missing the rawrecord strip context prefix", err)
			}
		})
	}
}

func TestStripRaw_IsIdempotent(t *testing.T) {
	once, err := StripRaw(json.RawMessage(redactedMessage))
	if err != nil {
		t.Fatalf("StripRaw (first pass): %v", err)
	}
	twice, err := StripRaw(once)
	if err != nil {
		t.Fatalf("StripRaw (second pass): %v", err)
	}
	if string(once) != string(twice) {
		t.Errorf("stripping is not idempotent:\nonce:  %s\ntwice: %s", once, twice)
	}
}
