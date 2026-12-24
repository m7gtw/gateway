// Package tokenestimate counts ordinary text tokens using embedded BPE ranks.
package tokenestimate

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"container/heap"
	_ "embed"
	"encoding/base64"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

//go:embed cl100k_base.tiktoken.gz
var clRanks []byte

//go:embed o200k_base.tiktoken.gz
var oRanks []byte

const space = `\x09-\x0d\x20\x85\p{Z}`
const contraction = `(?i:'s|'t|'re|'ve|'m|'ll|'d)`

type encoding struct {
	ranks      map[string]int
	pieces     *regexp.Regexp
	whitespace *regexp.Regexp
}

func load(data []byte, pattern string) *encoding {
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		panic(err)
	} // A corrupt embedded build asset.
	defer reader.Close()
	ranks := make(map[string]int)
	lines := bufio.NewScanner(reader)
	for lines.Scan() {
		encoded, decimal, ok := strings.Cut(lines.Text(), " ")
		token, decodeErr := base64.StdEncoding.DecodeString(encoded)
		rank, rankErr := strconv.Atoi(decimal)
		if !ok || decodeErr != nil || rankErr != nil || rank != len(ranks) {
			panic("invalid embedded tokenizer rank")
		}
		ranks[string(token)] = rank
	}
	if err := lines.Err(); err != nil {
		panic(err)
	}
	return &encoding{ranks: ranks, pieces: regexp.MustCompile("^(?:" + pattern + ")"), whitespace: regexp.MustCompile("^[" + space + "]+")}
}

var cl = sync.OnceValue(func() *encoding {
	return load(clRanks, contraction+`|[^\r\n\p{L}\p{N}]?\p{L}+|\p{N}{1,3}| ?[^`+space+`\p{L}\p{N}]+[\r\n]*`)
})

var o = sync.OnceValue(func() *encoding {
	const prefix = `[^\r\n\p{L}\p{N}]?`
	const upper = `[\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]`
	const lower = `[\p{Ll}\p{Lm}\p{Lo}\p{M}]`
	return load(oRanks, prefix+upper+"*"+lower+"+"+contraction+"?|"+
		prefix+upper+"+"+lower+"*"+contraction+`?|\p{N}{1,3}| ?[^`+space+`\p{L}\p{N}]+[\r\n/]*`)
})

// Count uses o200k for OpenAI's newer families and cl100k for older and
// unfamiliar token-priced models. Provider framing and special tokens are
// outside ordinary text counts.
func Count(model, text string) int64 {
	if text == "" {
		return 0
	}
	model = strings.ToLower(model)
	if i := strings.LastIndexByte(model, '/'); i >= 0 {
		model = model[i+1:]
	}
	if strings.HasPrefix(model, "gpt-4o") || strings.HasPrefix(model, "gpt-4.1") ||
		strings.HasPrefix(model, "gpt-4.5") || strings.HasPrefix(model, "gpt-5") ||
		strings.HasPrefix(model, "chatgpt-") || strings.HasPrefix(model, "o1") ||
		strings.HasPrefix(model, "o3") || strings.HasPrefix(model, "o4") {
		return o().count(text)
	}
	return cl().count(text)
}

func (e *encoding) count(text string) int64 {
	var total int64
	for len(text) > 0 {
		end := 0
		if match := e.pieces.FindStringIndex(text); match != nil {
			end = match[1]
		} else if match := e.whitespace.FindStringIndex(text); match != nil {
			end = match[1]
			if end < len(text) {
				if newline := strings.LastIndexAny(text[:end], "\r\n"); newline >= 0 {
					end = newline + 1
				} else if _, last := utf8.DecodeLastRuneInString(text[:end]); end > last {
					end -= last
				}
			}
		} else {
			_, end = utf8.DecodeRuneInString(text)
		}
		total += int64(e.countPiece(text[:end]))
		text = text[end:]
	}
	return total
}

type merge struct{ left, middle, end, rank int }
type mergeHeap []merge

func (h mergeHeap) Len() int { return len(h) }
func (h mergeHeap) Less(i, j int) bool {
	return h[i].rank < h[j].rank || h[i].rank == h[j].rank && h[i].left < h[j].left
}
func (h mergeHeap) Swap(i, j int)   { h[i], h[j] = h[j], h[i] }
func (h *mergeHeap) Push(value any) { *h = append(*h, value.(merge)) }
func (h *mergeHeap) Pop() any {
	old := *h
	value := old[len(old)-1]
	*h = old[:len(old)-1]
	return value
}

func (e *encoding) countPiece(text string) int {
	if _, found := e.ranks[text]; found || len(text) < 2 {
		return 1
	}
	// Adjacent live tokens are indexed by their original byte boundaries.
	// The heap gives rank order and makes long runs O(n log n).
	next, prev := make([]int, len(text)+1), make([]int, len(text)+1)
	var queue mergeHeap
	push := func(left int) {
		if left < 0 || next[left] == len(text) {
			return
		}
		middle := next[left]
		end := next[middle]
		if rank, ok := e.ranks[text[left:end]]; ok {
			heap.Push(&queue, merge{left, middle, end, rank})
		}
	}
	for i := range next {
		next[i], prev[i] = i+1, i-1
	}
	for i := 0; i < len(text); i++ {
		push(i)
	}
	count := len(text)
	for queue.Len() > 0 {
		m := heap.Pop(&queue).(merge)
		if next[m.left] != m.middle || next[m.middle] != m.end {
			continue
		}
		next[m.left], prev[m.end], next[m.middle] = m.end, m.left, -1
		count--
		push(prev[m.left])
		push(m.left)
	}
	return count
}
