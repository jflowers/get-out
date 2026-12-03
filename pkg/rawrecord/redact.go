package rawrecord

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// StripRaw removes the sensitive text fields from raw — the Slack message
// object as observed by the collector — while preserving its structure and
// identifiers, and returns the stripped object as compact JSON.
//
// StripRaw always strips: the caller owns the redaction decision and calls
// it only when the message is being redacted (RedactionInfo.Redacted is
// true), keeping raw unchanged otherwise, so "return the raw object
// unchanged when the message is not redacted" is the caller's behavior.
//
// The stripped set is the contract minimum enumerated by the raw record
// schema (raw-jsonl-record-schema design decision 3): the top-level text;
// blocks[].text.text, blocks[].elements[].text, and
// blocks[].fields[].value; attachments[].text, fallback, pretext, title,
// and fields[].value; and files[].name and files[].title. Stripping is
// structural and recursive: elements nested inside elements (rich text),
// fields, and blocks nested inside attachments are stripped at any depth.
// Everything else — identifiers, timestamps, types, counts, and URLs — is
// preserved untouched, so the stripped object still carries ts, user,
// type, and file IDs. Text-bearing fields beyond this set are the redaction
// policy's call (issue #22); because StripRaw removes only the fields
// named above, a writer MAY pre-strip policy-specific fields before
// calling it and they survive the re-encode.
//
// The stripped object is re-encoded compactly with object keys sorted and
// numbers kept in their exact lexical form, so the operation is
// deterministic and idempotent: stripping an already-stripped object
// returns identical bytes.
//
// nil and empty input are returned unchanged. Input that is not exactly
// one JSON object returns an error.
func StripRaw(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	root, err := decodeMessageObject(raw)
	if err != nil {
		return nil, fmt.Errorf("rawrecord: strip raw: decode: %w", err)
	}
	// The message's own text is the primary sensitive field.
	stripTextField(root)
	for key, value := range root {
		stripValue(key, value)
	}
	stripped, err := json.Marshal(root)
	if err != nil {
		return nil, fmt.Errorf("rawrecord: strip raw: encode: %w", err)
	}
	return stripped, nil
}

// decodeMessageObject decodes raw as exactly one JSON object, preserving
// every number in its lexical form (json.Number) so re-encoding cannot
// alter number values. A top-level JSON null decodes to a nil map and is
// accepted; whitespace-only input and any trailing data after the object
// are rejected, matching json.Unmarshal's strictness.
func decodeMessageObject(raw json.RawMessage) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	// Reading the next token succeeds only on trailing data or garbage;
	// a clean stream of exactly one value ends with io.EOF.
	if _, err := dec.Token(); err != io.EOF {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("trailing data after JSON object")
	}
	return root, nil
}

// stripValue walks a decoded JSON value found under key and strips the
// sensitive fields of the Slack container kinds, recursing into objects
// and arrays. Scalars are left untouched; since stripping only deletes
// keys, the freshly decoded tree is mutated in place and no value is ever
// replaced.
func stripValue(key string, value any) {
	switch value := value.(type) {
	case map[string]any:
		stripObject(key, value)
	case []any:
		for _, element := range value {
			stripValue(key, element)
		}
	}
}

// stripObject applies the strip rules for a Slack container object found
// under key: blocks and elements lose their text, attachments lose their
// text-bearing fields, files lose their name and title, and field objects
// lose their value. Objects under any other key are recursed without
// direct stripping — their nested blocks, elements, attachments, files,
// and fields are still found and stripped by the recursion.
func stripObject(key string, obj map[string]any) {
	switch key {
	case "blocks", "elements":
		// blocks[].text.text and blocks[].elements[].text.
		stripTextField(obj)
	case "attachments":
		// attachments[].text, fallback, pretext, and title.
		delete(obj, "fallback")
		delete(obj, "pretext")
		delete(obj, "title")
		stripTextField(obj)
	case "files":
		// files[].name and files[].title.
		delete(obj, "name")
		delete(obj, "title")
	case "fields":
		// blocks[].fields[].value and attachments[].fields[].value.
		delete(obj, "value")
	}
	for k, v := range obj {
		stripValue(k, v)
	}
}

// stripTextField removes user-readable text from a container's text field.
// Slack represents text either as a composition object whose inner text
// key carries the string ({"type":"plain_text","text":"…"}) or as a plain
// string value; both forms are stripped, and a container without a text
// field is left untouched.
func stripTextField(obj map[string]any) {
	if text, ok := obj["text"]; ok {
		if composition, ok := text.(map[string]any); ok {
			delete(composition, "text")
			return
		}
		delete(obj, "text")
	}
}
