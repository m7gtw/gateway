package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Presidio is an open-source PII analyzer. It runs next to the gateway;
// each entity of a configured type at or above the score threshold is a
// finding. A block guardrail refuses the text; a mask guardrail
// (guardrail_presidio_mask) puts [REDACTED:<ENTITY>] in place of each
// finding, by the character offsets the analyzer answers.
const presidioMaxChars = 100000

// errPresidioSpan: a finding whose offsets do not fit the text sent. A mask
// cannot place it, so it is a service failure and on_error decides.
var errPresidioSpan = errors.New("presidio answered a finding without usable offsets")

// piiSpan is one finding, in characters (Unicode code points) of the text
// sent, as the analyzer counts them.
type piiSpan struct {
	start, end int
	entity     string
}

// presidioAnalyze returns the findings of the guardrail's entities at or
// above its score, in the order of the text. Offsets are checked only when
// placed is set: a block needs none.
func (s *Server) presidioAnalyze(ctx context.Context, g config.Guardrail, text string, placed bool) ([]piiSpan, error) {
	size := len([]rune(text))
	if size > presidioMaxChars {
		return nil, fmt.Errorf("%w: the PII analyzer", errGuardrailTextTooLarge)
	}
	body, _ := json.Marshal(map[string]any{"text": text, "language": g.Provider.Lang(), "entities": g.Provider.Entities, "score_threshold": g.Provider.MinScore()})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(g.Provider.Endpoint, "/")+"/analyze", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	corekit.PropagateTrace(ctx, req)
	if g.Provider.APIKeyEnv != "" {
		req.Header.Set("Authorization", "Bearer "+config.Secret(g.Provider.APIKeyEnv))
	}
	client := *s.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("presidio status %d", resp.StatusCode)
	}
	var results []struct {
		Entity string  `json:"entity_type"`
		Score  float64 `json:"score"`
		// Any JSON number: a compatible analyzer may write 9 or 9.0, and a
		// block needs neither.
		Start *float64 `json:"start"`
		End   *float64 `json:"end"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&results); err != nil {
		return nil, err
	}
	wanted := map[string]bool{}
	for _, e := range g.Provider.Entities {
		wanted[e] = true
	}
	var spans []piiSpan
	for _, r := range results {
		// The analyzer already filters by entities and score; checking again
		// keeps a misbehaving analyzer from widening what blocks or masks.
		if !wanted[r.Entity] || r.Score < g.Provider.MinScore() {
			continue
		}
		span := piiSpan{entity: r.Entity}
		if placed {
			if r.Start == nil || r.End == nil || *r.Start != math.Trunc(*r.Start) || *r.End != math.Trunc(*r.End) || *r.Start < 0 || *r.End <= *r.Start || *r.End > float64(size) {
				return nil, errPresidioSpan
			}
			span.start, span.end = int(*r.Start), int(*r.End)
		}
		spans = append(spans, span)
	}
	sort.SliceStable(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].end > spans[j].end
	})
	return spans, nil
}

func (s *Server) checkPresidio(ctx context.Context, g config.Guardrail, text string) (int, []string, error) {
	spans, err := s.presidioAnalyze(ctx, g, text, false)
	labels := make([]string, 0, len(spans))
	for _, span := range spans {
		labels = append(labels, span.entity)
	}
	return len(spans), labels, err
}

// mergeSpans joins findings that overlap into one, under the entity of the
// one that starts first (the longest of those that start together), so a
// value two recognizers both found is replaced once and whole.
func mergeSpans(spans []piiSpan) []piiSpan {
	var out []piiSpan
	for _, span := range spans {
		if n := len(out); n > 0 && span.start < out[n-1].end {
			out[n-1].end = max(out[n-1].end, span.end)
			continue
		}
		out = append(out, span)
	}
	return out
}

// unmasked drops the findings that lie inside a placeholder this guardrail
// writes, [REDACTED:<ENTITY>] for one of its own entity types: text it
// replaced on the window before, which a model may read as an entity again.
// Masking it twice would garble the answer, and in a stream it would end
// the answer for a value that was never sent. Only those exact
// placeholders count: the name is one of the guardrail's entities, so a
// client cannot wrap a real value in brackets to hide it. The same holds
// for a placeholder the request's reversible masks issued (vault, when the
// request has one): it stands for a value already taken out.
func unmasked(spans []piiSpan, text []rune, entities []string, vault *placeholderVault) []piiSpan {
	out := spans[:0]
	for _, span := range spans {
		open := span.start
		for open > 0 && text[open] != '[' && span.start-open < 50 {
			open--
		}
		shut := span.end - 1
		for shut < len(text)-1 && text[shut] != ']' && shut-span.end < 50 {
			shut++
		}
		bracketed := string(text[open : shut+1])
		if vault != nil && vault.holds(bracketed) {
			continue
		}
		name, wrapped := strings.CutPrefix(bracketed, "[REDACTED:")
		name, closed := strings.CutSuffix(name, "]")
		if !wrapped || !closed || !slices.Contains(entities, name) {
			out = append(out, span)
		}
	}
	return out
}

// presidioMasked is one analysis of several texts: each text with its
// findings replaced, how many findings there were and where each one
// started, per text, in characters of the text sent.
type presidioMasked struct {
	texts    []string
	findings int
	changed  int
	labels   []string
	// first is, per text, the character where its first finding starts, or
	// -1: a stream cannot rewrite a finding that starts in text already sent.
	first []int
}

// verdict is the rewrite in the shape the input and output stages apply.
func (m presidioMasked) verdict() genericVerdict {
	if m.changed == 0 {
		return genericVerdict{}
	}
	return genericVerdict{texts: m.texts, changed: m.changed, findings: m.findings}
}

// presidioMask sends the texts to the analyzer in one call, joined by line
// breaks, and replaces every finding with [REDACTED:<ENTITY>]. A finding
// that runs over the end of a text is replaced in each text it touches, so
// no part of it stays. Empty texts are not sent. vault is the request's
// reversible masking vault, if any: a placeholder it issued is never a
// finding. placeholder, when set, chooses what replaces a finding instead
// (a reversible mask at the input stage).
func (s *Server) presidioMask(ctx context.Context, g config.Guardrail, texts []string, vault *placeholderVault, placeholder func(entity, found string) string) (presidioMasked, error) {
	out := presidioMasked{texts: append([]string{}, texts...), first: make([]int, len(texts))}
	for i := range out.first {
		out.first[i] = -1
	}
	joined := strings.Join(texts, "\n")
	if strings.TrimSpace(joined) == "" {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, g.Provider.CheckTimeout())
	defer cancel()
	spans, err := s.presidioAnalyze(ctx, g, joined, true)
	if err != nil {
		return presidioMasked{}, err
	}
	spans = mergeSpans(unmasked(spans, []rune(joined), g.Provider.Entities, vault))
	out.findings = len(spans)
	for _, span := range spans {
		out.labels = append(out.labels, span.entity)
	}
	offset := 0
	for i, text := range texts {
		runes := []rune(text)
		end := offset + len(runes)
		var b strings.Builder
		at := 0
		for _, span := range spans {
			from, to := max(span.start, offset)-offset, min(span.end, end)-offset
			if from >= to {
				continue
			}
			if out.first[i] < 0 {
				out.first[i] = from
			}
			b.WriteString(string(runes[at:from]))
			if placeholder != nil {
				b.WriteString(placeholder(span.entity, string(runes[from:to])))
			} else {
				b.WriteString("[REDACTED:" + span.entity + "]")
			}
			at = to
		}
		if out.first[i] >= 0 {
			b.WriteString(string(runes[at:]))
			out.texts[i] = b.String()
			out.changed++
		}
		// The line break that joined this text to the next.
		offset = end + 1
	}
	return out, nil
}
