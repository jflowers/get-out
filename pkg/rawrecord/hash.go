package rawrecord

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// ContentHash returns the lowercase hexadecimal SHA-256 digest of rawMsg
// serialized as canonical JSON — the value MessageRecord.ContentSHA256
// carries and the deduplication key is built from.
//
// The collector computes the digest over the pre-redaction Slack message
// object, before StripRaw or any redaction policy rewrites the content:
// redaction changes what a record reveals, not which message it is, so the
// digest MUST be taken over the message exactly as observed (spec
// requirement Content Hash, raw-jsonl-record-schema design decision 7).
// Passing the pre-redaction object is the caller's obligation; two
// observations of the same unchanged message then produce the same digest,
// and any change to the observed content produces a different one.
//
// The canonical form is:
//
//   - object keys sorted recursively in byte order — the order encoding/json
//     gives map keys — so key order in the input never affects the digest;
//   - array order preserved, so reordering elements is a content change;
//   - numbers written in their exact lexical form via json.Number, so 1,
//     1.0, and 1e0 remain distinct and callers MUST use consistent numeric
//     encoding, as Slack's own serialization does;
//   - no insignificant whitespace;
//   - strings encoded by encoding/json with HTML escaping disabled, so
//     "<", ">", and "&" stay literal (U+2028 and U+2029 are always
//     escaped), matching the form other JSON implementations produce.
//
// The digest is over these canonical UTF-8 bytes. Input that is not exactly
// one JSON value is rejected, as are objects with duplicate keys — decoding
// into a Go map silently keeps only the last of a repeated key, which would
// make the digest depend on map semantics rather than on the bytes the
// collector observed — and non-finite numbers (NaN, Infinity), which JSON
// cannot represent. Errors carry the "rawrecord: content hash:" context
// prefix and name the offending key or number by its JSON Pointer location,
// for example /blocks/0/text.
//
// ContentHash is pure and testable: it performs no I/O, touches no global
// state, never modifies rawMsg, depends on nothing but its input, and is
// safe for concurrent use.
func ContentHash(rawMsg json.RawMessage) (string, error) {
	if len(rawMsg) == 0 {
		return "", errors.New("rawrecord: content hash: empty message")
	}

	// Decode first: this is the pass that proves rawMsg is exactly one
	// valid JSON value, so the later passes only add their own findings.
	value, err := decodeJSONValue(rawMsg)
	if err != nil {
		return "", fmt.Errorf("rawrecord: content hash: decode: %w", err)
	}
	if err := checkDuplicateKeys(rawMsg); err != nil {
		return "", fmt.Errorf("rawrecord: content hash: %w", err)
	}
	if err := checkNumbers(value, ""); err != nil {
		return "", fmt.Errorf("rawrecord: content hash: %w", err)
	}
	canonical, err := encodeCanonicalJSON(value)
	if err != nil {
		return "", fmt.Errorf("rawrecord: content hash: encode canonical JSON: %w", err)
	}

	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// decodeJSONValue decodes raw as exactly one JSON value of any shape,
// preserving every number in its lexical form (json.Number) so the canonical
// re-encoding cannot alter number values. An empty or whitespace-only stream
// is reported as "no JSON value in input" rather than the decoder's bare
// io.EOF, and any trailing data after the value is rejected, matching
// json.Unmarshal's strictness.
func decodeJSONValue(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("no JSON value in input")
		}
		return nil, err
	}
	// Reading the next token succeeds only on trailing data or garbage; a
	// clean stream of exactly one value ends with io.EOF.
	if _, err := dec.Token(); err != io.EOF {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("trailing data after JSON value")
	}
	return value, nil
}

// checkDuplicateKeys reports an error if raw contains an object with two
// occurrences of the same key. Decoding raw into a map silently keeps only
// the last value of a repeated key, which would make the digest depend on
// map semantics rather than on the bytes the collector observed, so
// duplicates are detected at the token level, before the decoded tree is
// hashed. raw MUST already be one valid JSON value — decodeJSONValue runs
// first — so the only reachable failure here is a duplicate key.
func checkDuplicateKeys(raw json.RawMessage) error {
	c := &duplicateChecker{dec: json.NewDecoder(bytes.NewReader(raw))}
	return c.readValue("")
}

// duplicateChecker walks a JSON token stream, tracking object keys to detect
// duplicates and the JSON Pointer path to name them.
type duplicateChecker struct {
	dec *json.Decoder
}

// readValue reads one complete value — the next token plus, for objects and
// arrays, everything up to their closing delimiter — rooted at the JSON
// Pointer path.
func (c *duplicateChecker) readValue(path string) error {
	tok, err := c.dec.Token()
	if err != nil {
		return err
	}
	return c.readValueToken(tok, path)
}

// readValueToken continues reading the value whose first token is tok,
// rooted at the JSON Pointer path. Container delimiters recurse; scalars
// are complete on their own.
func (c *duplicateChecker) readValueToken(tok json.Token, path string) error {
	switch tok {
	case json.Delim('{'):
		return c.readObject(path)
	case json.Delim('['):
		return c.readArray(path)
	case json.Delim('}'), json.Delim(']'):
		// A closing delimiter where a value is expected is malformed JSON,
		// unreachable after decodeJSONValue; fail loudly rather than
		// silently treat it as a scalar.
		return fmt.Errorf("unexpected closing delimiter %q", tok)
	default:
		// A string, number, boolean, or null: no keys inside.
		return nil
	}
}

// readObject reads an object's key/value pairs up to its closing brace,
// rooted at path, rejecting a key that appears twice in the same object.
// Keys are compared after escaping is resolved (a Token for a key is the
// decoded string), so "é" and "\u00e9" count as the same key.
func (c *duplicateChecker) readObject(path string) error {
	seen := make(map[string]struct{})
	for {
		tok, err := c.dec.Token()
		if err != nil {
			return err
		}
		if tok == json.Delim('}') {
			return nil
		}
		key, ok := tok.(string)
		if !ok {
			// Object keys are strings in valid JSON; unreachable after
			// decodeJSONValue.
			return fmt.Errorf("expected object key, got %v", tok)
		}
		if _, dup := seen[key]; dup {
			return fmt.Errorf("duplicate object key %q at %s", key, path+"/"+pointerSegment(key))
		}
		seen[key] = struct{}{}
		if err := c.readValue(path + "/" + pointerSegment(key)); err != nil {
			return err
		}
	}
}

// readArray reads an array's elements up to its closing bracket, rooted at
// path, giving each element its numeric position as its pointer segment.
func (c *duplicateChecker) readArray(path string) error {
	for i := 0; ; i++ {
		tok, err := c.dec.Token()
		if err != nil {
			return err
		}
		if tok == json.Delim(']') {
			return nil
		}
		if err := c.readValueToken(tok, path+"/"+strconv.Itoa(i)); err != nil {
			return err
		}
	}
}

// checkNumbers rejects non-finite and otherwise invalid numbers anywhere in
// the decoded value, naming the offender by its JSON Pointer location. The
// decoder cannot produce such a json.Number — bare NaN and Infinity are
// scanner-level syntax errors — but json.Number is a string, so this walk,
// not the decoder's behavior, is what makes "ContentHash rejects non-finite
// numbers" a property of the contract: every non-finite spelling fails
// validJSONNumber's grammar.
func checkNumbers(value any, path string) error {
	switch value := value.(type) {
	case map[string]any:
		for key, element := range value {
			if err := checkNumbers(element, path+"/"+pointerSegment(key)); err != nil {
				return err
			}
		}
	case []any:
		for i, element := range value {
			if err := checkNumbers(element, path+"/"+strconv.Itoa(i)); err != nil {
				return err
			}
		}
	case json.Number:
		if !validJSONNumber(value.String()) {
			return fmt.Errorf("non-finite or invalid number %q at %s", value, path)
		}
	}
	return nil
}

// validJSONNumber reports whether s is a valid JSON number literal per the
// RFC 8259 grammar, -?(0|[1-9][0-9]*)(.[0-9]+)?([eE][+-]?[0-9]+)?. Every
// non-finite spelling — NaN, Infinity, -Infinity — and every malformed
// literal fails this grammar, so it doubles as the non-finite-number
// rejection; JSON numbers are finite by construction.
func validJSONNumber(s string) bool {
	i := 0
	if i < len(s) && s[i] == '-' {
		i++
	}
	switch {
	case i < len(s) && s[i] == '0':
		i++
	case i < len(s) && s[i] >= '1' && s[i] <= '9':
		for i < len(s) && isDigit(s[i]) {
			i++
		}
	default:
		return false
	}
	if i < len(s) && s[i] == '.' {
		i++
		digits := 0
		for i < len(s) && isDigit(s[i]) {
			i++
			digits++
		}
		if digits == 0 {
			return false
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		digits := 0
		for i < len(s) && isDigit(s[i]) {
			i++
			digits++
		}
		if digits == 0 {
			return false
		}
	}
	return i == len(s)
}

// isDigit reports whether c is an ASCII decimal digit.
func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// encodeCanonicalJSON serializes a decoded JSON value in the canonical form
// ContentHash digests: object keys in byte order — encoding/json sorts map
// keys — array order preserved, no insignificant whitespace, numbers in
// their exact lexical form, and strings encoded with HTML escaping disabled
// so "<", ">", and "&" stay literal. Encoder.Encode appends a trailing
// newline that is not part of the form and is trimmed here.
func encodeCanonicalJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// pointerSegment escapes a key as a JSON Pointer segment per RFC 6901: "~"
// becomes "~0" and "/" becomes "~1", so keys containing either character
// still produce an unambiguous location. The tilde is escaped first so the
// "~1" this introduces is not itself escaped again.
func pointerSegment(key string) string {
	return strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}
