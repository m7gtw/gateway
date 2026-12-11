package config

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// SystemPromptLeakFlag enables the system_prompt_leak detector of output
// guardrails (OWASP LLM07:2025, system prompt leakage).
const SystemPromptLeakFlag = "system_prompt_leak_check"

// PromptLeakDetector is the detector that finds an answer reciting the
// request's system prompt: the one an operator enforces and the one the
// client sends. Unlike the other detectors it has no fixed pattern; each
// request carries its own reference (WithPromptLeak).
const PromptLeakDetector = "system_prompt_leak"

// The detector compares words: runs of letters and digits, lowercased, so
// case, punctuation, whitespace, line breaks and Markdown around the words
// do not hide a recitation. These bounds are fixed and documented
// (https://m7gtw.com/docs/features/guardrails/#system-prompt-leak):
const (
	// PromptLeakWindowWords consecutive words of a system prompt found in an
	// answer are a recitation, exact or near-verbatim.
	PromptLeakWindowWords = 8
	// PromptLeakShortWords is the fewest words a system prompt shorter than
	// the window must have to be matched whole; a shorter one cannot be
	// told from ordinary text and is not checked.
	PromptLeakShortWords = 4
	// PromptLeakGapWords recited parts separated by at most this many other
	// words are one finding, so a recitation with a changed word or two is
	// masked whole.
	PromptLeakGapWords = 3
	// PromptLeakMaxBytes bounds the system prompt text a request keeps for
	// the check; text past it is not checked.
	PromptLeakMaxBytes = 64 << 10
)

// PromptLeakReference is one request's system prompts, prepared for the
// check: the hashed windows of their words, and the prompts shorter than a
// window, whole. It is read-only once built and shared by the guardrails of
// the request.
type PromptLeakReference struct {
	windows map[uint64]struct{}
	short   [][]uint64
}

// NewPromptLeakReference prepares the system prompts of a request; nil
// when none is long enough to check.
func NewPromptLeakReference(prompts []string) *PromptLeakReference {
	ref := &PromptLeakReference{}
	budget := PromptLeakMaxBytes
	for _, prompt := range prompts {
		if budget <= 0 {
			break
		}
		if len(prompt) > budget {
			prompt = truncateUTF8(prompt, budget)
		}
		budget -= len(prompt)
		words := leakWords(prompt, nil)
		switch {
		case len(words) >= PromptLeakWindowWords:
			if ref.windows == nil {
				ref.windows = map[uint64]struct{}{}
			}
			for i := 0; i+PromptLeakWindowWords <= len(words); i++ {
				ref.windows[leakHash(words[i:i+PromptLeakWindowWords])] = struct{}{}
			}
		case len(words) >= PromptLeakShortWords:
			ref.short = append(ref.short, wordHashes(words))
		}
	}
	if ref.windows == nil && ref.short == nil {
		return nil
	}
	return ref
}

// Scan replaces each recited span of text with
// [REDACTED:system_prompt_leak] and returns how many there were.
func (ref *PromptLeakReference) Scan(text string) (string, int) {
	if ref == nil || text == "" {
		return text, 0
	}
	words := leakWords(text, nil)
	if len(words) < PromptLeakShortWords {
		return text, 0
	}
	matched := make([]bool, len(words))
	found := false
	if ref.windows != nil {
		for i := 0; i+PromptLeakWindowWords <= len(words); i++ {
			if _, ok := ref.windows[leakHash(words[i:i+PromptLeakWindowWords])]; ok {
				for j := i; j < i+PromptLeakWindowWords; j++ {
					matched[j] = true
				}
				found = true
			}
		}
	}
	for _, prompt := range ref.short {
		for i := 0; i+len(prompt) <= len(words); i++ {
			if wordsEqual(words[i:i+len(prompt)], prompt) {
				for j := i; j < i+len(prompt); j++ {
					matched[j] = true
				}
				found = true
			}
		}
	}
	if !found {
		return text, 0
	}
	// The spans, with short gaps between recited parts folded in.
	type span struct{ from, to int }
	var spans []span
	for i := 0; i < len(words); i++ {
		if !matched[i] {
			continue
		}
		j := i
		for j+1 < len(words) && matched[j+1] {
			j++
		}
		if n := len(spans); n > 0 && i-spans[n-1].to-1 <= PromptLeakGapWords {
			spans[n-1].to = j
		} else {
			spans = append(spans, span{i, j})
		}
		i = j
	}
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	for _, s := range spans {
		b.WriteString(text[last:words[s.from].start])
		b.WriteString("[REDACTED:" + PromptLeakDetector + "]")
		last = words[s.to].end
	}
	b.WriteString(text[last:])
	return b.String(), len(spans)
}

type leakWord struct {
	hash       uint64
	start, end int
}

// FNV-1a, inlined so a word costs no allocation.
const (
	fnvOffset = 14695981039346656037
	fnvPrime  = 1099511628211
)

// leakWords splits text into runs of letters and digits, each with the
// hash of its lowercased runes and its byte offsets in text.
func leakWords(text string, out []leakWord) []leakWord {
	start := -1
	var h uint64
	for i, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if start < 0 {
				start, h = i, fnvOffset
			}
			var buf [utf8.UTFMax]byte
			n := utf8.EncodeRune(buf[:], unicode.ToLower(r))
			for _, c := range buf[:n] {
				h = (h ^ uint64(c)) * fnvPrime
			}
			continue
		}
		if start >= 0 {
			out = append(out, leakWord{hash: h, start: start, end: i})
			start = -1
		}
	}
	if start >= 0 {
		out = append(out, leakWord{hash: h, start: start, end: len(text)})
	}
	return out
}

// leakHash combines the hashes of a window's words in order.
func leakHash(words []leakWord) uint64 {
	h := uint64(fnvOffset)
	for _, w := range words {
		h = (h ^ w.hash) * fnvPrime
		h ^= h >> 29
	}
	return h
}

func wordHashes(words []leakWord) []uint64 {
	out := make([]uint64, len(words))
	for i, w := range words {
		out[i] = w.hash
	}
	return out
}

func wordsEqual(words []leakWord, prompt []uint64) bool {
	for i, w := range words {
		if w.hash != prompt[i] {
			return false
		}
	}
	return true
}

func truncateUTF8(s string, n int) string {
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// ChecksPromptLeak reports whether the guardrail lists the
// system_prompt_leak detector.
func (g Guardrail) ChecksPromptLeak() bool {
	for _, d := range g.Detectors {
		if d == PromptLeakDetector {
			return true
		}
	}
	return false
}

// WithPromptLeak is the guardrail for one request whose answer is checked
// against ref, the request's system prompts. The configured guardrail never
// carries one: its system_prompt_leak detector finds nothing.
func (g Guardrail) WithPromptLeak(ref *PromptLeakReference) Guardrail {
	g.promptLeak = ref
	return g
}
