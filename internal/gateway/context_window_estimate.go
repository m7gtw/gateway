package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"unicode"
	"unicode/utf8"
)

// The pre-dispatch context window check needs the input tokens of a
// request before any provider counts them. Without the provider's own
// tokenizer the count is estimated, and the estimate is built to stay at or
// below the real count, so the check refuses only requests the provider
// would refuse too:
//
//   - Only text the model reads is counted: message and system text, tool
//     call arguments and results, tool names, descriptions and parameter
//     names. Images, audio, files, documents, opaque reasoning state,
//     signatures, IDs, roles and the chat template's framing count zero.
//   - Text counts its pre-tokens, the pieces a byte-pair tokenizer splits
//     text into before merging: a word (with its apostrophe suffixes), a
//     run of up to three digits, a run of other symbols. A tokenizer of the
//     common modern family (cl100k, o200k, Llama 3, Qwen) never merges
//     across those boundaries, so each counted piece is at least one real
//     token; the segmentation here is coarser than each of them (a single
//     symbol before a word counts with the word; whitespace counts zero).
//     A SentencePiece tokenizer splits words, digits and punctuation at
//     least as finely.
//
// The estimate is therefore a floor on the measured tokenizers, typically
// well below the real count (https://m7gtw.com/docs/features/context-window-check/ records the
// measurement); the operator's margin covers a tokenizer that was not
// measured. A run of letters from a script written without spaces (Han,
// kana, Thai...) counts one piece for every contextUnspacedRun letters, the
// longest such run one token of the measured vocabularies holds.

// contextUnspacedRun is the most letters of an unspaced script that a
// single token of the measured vocabularies holds.
const contextUnspacedRun = 20

// contextTopLevel are the request members whose text the model reads:
// Chat Completions (messages, tools, functions), Messages (system,
// messages, tools), Responses (instructions, input, tools) and
// GenerateContent (contents, systemInstruction, tools).
var contextTopLevel = map[string]bool{"messages": true, "system": true, "instructions": true, "input": true, "tools": true, "functions": true, "prompt": true,
	"contents": true, "systemInstruction": true, "system_instruction": true}

// contextSkipped are members whose value is not text the model reads as
// such, or not text at all: media and files (often base64), opaque state,
// identifiers and the structural members of content parts. Their size can
// dwarf the text, so counting them would overstate the input.
var contextSkipped = map[string]bool{
	"image_url": true, "image": true, "input_image": true, "source": true, "data": true, "file": true, "file_data": true, "file_url": true,
	"file_id": true, "input_audio": true, "audio": true, "video": true, "video_url": true, "document": true, "inline_data": true,
	"encrypted_content": true, "signature": true, "thinking": true, "redacted_thinking": true, "summary": true, "reasoning": true,
	"cache_control": true, "citations": true, "annotations": true, "logprobs": true, "metadata": true, "id": true, "call_id": true,
	"tool_call_id": true, "tool_use_id": true, "type": true, "role": true, "status": true, "strict": true, "detail": true, "format": true,
	"inlineData": true, "fileData": true, "thoughtSignature": true, "thought_signature": true, "thought": true,
}

// contextText are the members whose string value is text the model reads.
var contextText = map[string]bool{"content": true, "text": true, "arguments": true, "output": true, "instructions": true, "system": true,
	"description": true, "name": true, "input": true, "refusal": true, "prompt": true}

// contextSchema are members holding a JSON Schema: its property names and
// descriptive strings are read, its keywords are framing.
var contextSchema = map[string]bool{"parameters": true, "input_schema": true, "schema": true, "parametersJsonSchema": true}

// contextSchemaText are the schema keywords whose string values the model
// reads (an enum or const lists values; type names are rendered too). A
// title is left out: some renderings of function tools drop it.
var contextSchemaText = map[string]bool{"description": true, "enum": true, "const": true, "type": true}

type contextMode uint8

const (
	contextContent contextMode = iota
	// contextJSON is a tool call's input object: keys and leaves count.
	contextJSON
	// contextSchemaMode is a JSON Schema object; contextProperties is the
	// map of its properties, whose keys are parameter names, and
	// contextDefinitions a map of named schemas whose names are not read.
	contextSchemaMode
	contextProperties
	contextDefinitions
	contextSkip
)

// estimateInputMembers is estimateInputTokens per top-level member.
func estimateInputMembers(body map[string]json.RawMessage) map[string]int64 {
	members := map[string]int64{}
	for key, raw := range body {
		if !contextTopLevel[key] {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		n, _ := contextWalk(dec, contextContent, key)
		members[key] = n
	}
	return members
}

// contextWalk reads one JSON value from dec and counts it under mode. key
// is the member that holds it (an array's elements keep the array's key).
func contextWalk(dec *json.Decoder, mode contextMode, key string) (int64, error) {
	tok, err := dec.Token()
	if err != nil {
		return 0, err
	}
	switch v := tok.(type) {
	case json.Delim:
		if v == '[' {
			var n int64
			for dec.More() {
				m, err := contextWalk(dec, mode, key)
				n += m
				if err != nil {
					return n, err
				}
			}
			_, err := dec.Token()
			return n, err
		}
		if v != '{' {
			return 0, io.ErrUnexpectedEOF
		}
		// text and thought track a Gemini part marked "thought": true, a
		// replayed thought summary that is not model input, in whichever
		// order its members come.
		var n, text int64
		thought := false
		for dec.More() {
			nameTok, err := dec.Token()
			if err != nil {
				return n, err
			}
			name, _ := nameTok.(string)
			child := mode
			switch mode {
			case contextContent:
				switch {
				case name == "thought":
					var flag any
					if err := dec.Decode(&flag); err != nil {
						return n, err
					}
					thought = thought || flag == true
					continue
				case contextSkipped[name]:
					child = contextSkip
				case contextSchema[name]:
					child = contextSchemaMode
				case name == "input" || name == "args" || name == "response":
					// A tool call's input (Gemini: args) or a function's
					// response object is read as JSON; a string input is
					// ordinary text, counted as such.
					child = contextJSON
				}
			case contextJSON:
				n += textTokenFloor(name)
			case contextSchemaMode:
				switch name {
				case "properties", "patternProperties":
					child = contextProperties
				case "$defs", "definitions":
					child = contextDefinitions
				case "examples", "default", "required", "$ref", "$schema", "$id", "pattern":
					child = contextSkip
				}
			case contextProperties:
				n += textTokenFloor(name)
				child = contextSchemaMode
			case contextDefinitions:
				child = contextSchemaMode
			}
			m, err := contextWalk(dec, child, name)
			n += m
			if mode == contextContent && name == "text" {
				text += m
			}
			if err != nil {
				return n, err
			}
		}
		if thought {
			n -= text
		}
		_, err := dec.Token()
		return n, err
	case string:
		switch mode {
		case contextContent:
			if contextText[key] {
				return textTokenFloor(v), nil
			}
		case contextJSON:
			return textTokenFloor(v), nil
		case contextSchemaMode:
			if contextSchemaText[key] {
				return textTokenFloor(v), nil
			}
		}
	case json.Number:
		if mode == contextJSON {
			return textTokenFloor(v.String()), nil
		}
	case bool, nil:
		if mode == contextJSON {
			return 1, nil
		}
	}
	return 0, nil
}

// textTokenFloor counts the pre-tokens of s (see the comment at the top of
// this file): at most the tokens a cl100k- or o200k-family tokenizer, or a
// SentencePiece one, produces for s.
func textTokenFloor(s string) int64 {
	var n int64
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case unicode.IsLetter(r):
			// A word, with its marks, joiners and apostrophe-joined parts
			// ("don't" is one pre-token in o200k). An unspaced script
			// counts by length.
			unspaced := 0
			for i < len(s) {
				r, size = utf8.DecodeRuneInString(s[i:])
				if unicode.IsLetter(r) || contextJoiner(r) {
					if contextUnspaced(r) {
						unspaced++
					}
					i += size
					continue
				}
				if (r == '\'' || r == '’') && i+size < len(s) {
					if next, _ := utf8.DecodeRuneInString(s[i+size:]); unicode.IsLetter(next) {
						i += size
						continue
					}
				}
				break
			}
			if unspaced == 0 {
				n++
			} else {
				n += int64((unspaced + contextUnspacedRun - 1) / contextUnspacedRun)
			}
		case unicode.IsDigit(r):
			// A run of decimal digits is one piece: an older byte-pair
			// vocabulary holds up to 32 digits in one token.
			for i < len(s) {
				r, size = utf8.DecodeRuneInString(s[i:])
				if !unicode.IsDigit(r) {
					break
				}
				i += size
			}
			n++
		case unicode.IsSpace(r):
			i += size
		default:
			// Symbols, with the marks and joiners among them.
			symbols := 0
			for i < len(s) {
				r, size = utf8.DecodeRuneInString(s[i:])
				if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsSpace(r) {
					break
				}
				if !contextJoiner(r) {
					symbols++
				}
				i += size
			}
			// o200k keeps the line breaks and slashes after symbols in the
			// same pre-token ("}\n\n//").
			absorbed := false
			for i < len(s) && (s[i] == '\n' || s[i] == '\r' || s[i] == '/') {
				i++
				absorbed = true
			}
			// One symbol right before a word joins the word's pre-token.
			if symbols <= 1 && !absorbed && i < len(s) {
				if next, _ := utf8.DecodeRuneInString(s[i:]); unicode.IsLetter(next) {
					continue
				}
			}
			n++
		}
	}
	return n
}

// contextJoiner reports a rune that continues the piece before it instead
// of starting one: a combining mark or variation selector, a format
// character (zero-width joiners, soft hyphen), or punctuation of a
// particular script, which a SentencePiece vocabulary joins to that
// script's letters (the Arabic full stop, the Tibetan tsheg).
func contextJoiner(r rune) bool {
	if unicode.IsMark(r) || unicode.Is(unicode.Cf, r) {
		return true
	}
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsSpace(r) && !unicode.In(r, unicode.Common, unicode.Inherited)
}

// contextUnspaced reports a letter of a script written without spaces
// between words, where one letter run can be a whole sentence.
func contextUnspaced(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar, unicode.Tibetan)
}
