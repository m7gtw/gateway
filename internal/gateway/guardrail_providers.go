package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/eehooks"
	"github.com/m7gtw/gateway/internal/evaltypes"
	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// External guardrails: Azure AI Content Safety rates the request
// text for harm categories and, with Prompt Shields, for jailbreak attempts.
// They run after the local detectors, block only, and never see text a
// local block already stopped.

const contentSafetyAPI = "2024-09-01"
const contentSafetyMaxChars = 10000

// safetyProvider builds a provider value so the guardrail authenticates
// exactly like an Azure model connection: key header or Entra ID.
func safetyProvider(g config.Guardrail) *config.Provider {
	p := &config.Provider{ID: "guardrail:" + g.ID, Protocol: "openai", BaseURL: strings.TrimRight(g.Provider.Endpoint, "/")}
	if g.Provider.APIKeyEnv != "" {
		p.APIKeyEnv = g.Provider.APIKeyEnv
		p.Auth = &config.ProviderAuth{Type: "header", Header: "Ocp-Apim-Subscription-Key"}
	} else {
		p.Auth = &config.ProviderAuth{Type: "azure_entra"}
	}
	return p
}

func (s *Server) safetyCall(ctx context.Context, g config.Guardrail, path string, payload any, out any) error {
	body, _ := json.Marshal(payload)
	p := safetyProvider(g)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.BaseURL+path+"?api-version="+contentSafetyAPI, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	corekit.PropagateTrace(ctx, req)
	if err := s.authorizeUpstream(ctx, req, p, body); err != nil {
		return err
	}
	client := *s.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("content safety status %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

// chunks splits text for the service limit without breaking a rune.
func chunks(text string, size int) []string {
	runes := []rune(text)
	var out []string
	for start := 0; start < len(runes); start += size {
		out = append(out, string(runes[start:min(start+size, len(runes))]))
	}
	return out
}

// guardCall is what an external check may know about the request. stage is
// input (the request text, also when empty) or output (the answer).
type guardCall struct {
	caller                                   *config.Key
	requestID, traceID, alias, team, endUser string
	stage                                    string
	// console marks the console's guardrail tests (compliance and the
	// guardrail evaluation), which no client request makes.
	console bool
}

func (c guardCall) output() bool { return c.stage == "output" }

// errGuardrailTextTooLarge: the text is more than a service checks. On
// output it withholds the answer whatever on_error says, because the client
// chooses the answer's length and could otherwise turn a limit into a
// fail-open.
var errGuardrailTextTooLarge = evaltypes.ErrGuardrailTextTooLarge

// checkSafety returns how many findings block the request.
func (s *Server) checkSafety(ctx context.Context, g config.Guardrail, texts []string, call guardCall) (int, error) {
	n, _, err := s.checkSafetyVerdict(ctx, g, texts, call)
	return n, err
}

// checkSafetyVerdict also returns the labels of what blocked (categories,
// entity types, detectors), for the log and the alert event; never text.
func (s *Server) checkSafetyVerdict(ctx context.Context, g config.Guardrail, texts []string, call guardCall) (int, []string, error) {
	text := strings.TrimSpace(strings.Join(texts, "\n"))
	if text == "" {
		return 0, nil, nil
	}
	// The guardrail's own deadline (default 5 s) cancels the call.
	ctx, cancel := context.WithTimeout(ctx, g.Provider.CheckTimeout())
	defer cancel()
	var n int
	var labels []string
	var err error
	switch g.Provider.Type {
	case "presidio":
		n, labels, err = s.checkPresidio(ctx, g, text)
	case "moderation":
		suffix := ".guardrail"
		if call.output() {
			suffix = ".guardrail-output"
		}
		n, labels, err = s.checkModeration(ctx, g, text, call.caller, call.requestID+suffix)
	case "generic_api":
		n, labels, err = s.checkGenericGuardrail(ctx, g, texts, call)
	case "lakera_guard":
		n, labels, err = s.checkLakera(ctx, g, texts, call.output())
	case "extension":
		n, labels, err = s.checkExtensionSafety(ctx, g, texts, call)
	case "bedrock_guardrail":
		n, labels, err = s.checkBedrockGuardrail(ctx, g, text, call.output())
	case "judge":
		n, labels, err = s.checkJudge(ctx, g, texts, eehooks.GuardCall{Caller: call.caller, RequestID: call.requestID, TraceID: call.traceID, Alias: call.alias, Team: call.team, EndUser: call.endUser, Stage: call.stage, Console: call.console})
	default:
		n, labels, err = s.checkContentSafety(ctx, g, text, call.output())
	}
	return n, safetyLabels(labels), err
}

var safetyLabel = lazyregexp.New(`^[A-Za-z0-9_./-]{1,64}$`)

// safetyLabels keeps at most ten distinct, plain labels from a service
// answer, sorted: they reach logs and alert events, so nothing else may.
func safetyLabels(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range in {
		if safetyLabel.MatchString(l) && !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	sort.Strings(out)
	if len(out) > 10 {
		out = out[:10]
	}
	return out
}

// checkContentSafety is Azure AI Content Safety. On output only the harm
// categories run: Prompt Shields rates prompts, not answers.
func (s *Server) checkContentSafety(ctx context.Context, g config.Guardrail, text string, output bool) (int, []string, error) {
	findings := 0
	var labels []string
	if len(g.Provider.Categories) > 0 {
		parts := chunks(text, contentSafetyMaxChars)
		if len(parts) > 10 {
			return 0, nil, fmt.Errorf("%w: the safety service", errGuardrailTextTooLarge)
		}
		for _, part := range parts {
			var res struct {
				Categories []struct {
					Category string `json:"category"`
					Severity int    `json:"severity"`
				} `json:"categoriesAnalysis"`
			}
			if err := s.safetyCall(ctx, g, "/contentsafety/text:analyze", map[string]any{"text": part, "categories": g.Provider.Categories, "outputType": "EightSeverityLevels"}, &res); err != nil {
				return 0, nil, err
			}
			for _, c := range res.Categories {
				if c.Severity >= g.Provider.Threshold() {
					findings++
					labels = append(labels, c.Category)
				}
			}
		}
	}
	if g.Provider.PromptShields && !output {
		// The service reads at most 10k characters of prompt; the end of
		// the conversation is where an injection takes effect.
		runes := []rune(text)
		prompt := string(runes[max(0, len(runes)-contentSafetyMaxChars):])
		var res struct {
			User struct {
				Attack bool `json:"attackDetected"`
			} `json:"userPromptAnalysis"`
		}
		if err := s.safetyCall(ctx, g, "/contentsafety/text:shieldPrompt", map[string]any{"userPrompt": prompt, "documents": []string{}}, &res); err != nil {
			return 0, nil, err
		}
		if res.User.Attack {
			findings++
			labels = append(labels, "PromptAttack")
		}
	}
	return findings, labels, nil
}

// Presidio is an open-source PII analyzer.
// It runs next to the gateway; each entity of a configured type at or
// above the score threshold is a finding that blocks the request.
const presidioMaxChars = 100000

func (s *Server) checkPresidio(ctx context.Context, g config.Guardrail, text string) (int, []string, error) {
	if len([]rune(text)) > presidioMaxChars {
		return 0, nil, fmt.Errorf("%w: the PII analyzer", errGuardrailTextTooLarge)
	}
	body, _ := json.Marshal(map[string]any{"text": text, "language": g.Provider.Lang(), "entities": g.Provider.Entities, "score_threshold": g.Provider.MinScore()})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(g.Provider.Endpoint, "/")+"/analyze", bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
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
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, nil, fmt.Errorf("presidio status %d", resp.StatusCode)
	}
	var results []struct {
		Entity string  `json:"entity_type"`
		Score  float64 `json:"score"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&results); err != nil {
		return 0, nil, err
	}
	wanted := map[string]bool{}
	for _, e := range g.Provider.Entities {
		wanted[e] = true
	}
	findings := 0
	var labels []string
	for _, r := range results {
		// The analyzer already filters by entities and score; checking again
		// keeps a misbehaving analyzer from widening what blocks.
		if wanted[r.Entity] && r.Score >= g.Provider.MinScore() {
			findings++
			labels = append(labels, r.Entity)
		}
	}
	return findings, labels, nil
}

// Moderation guardrails send the request text to a moderations
// alias of this gateway, so any moderation provider works. The call runs as
// the caller, narrowed to that alias, so the request log and the usage
// ledger see it; the key needs no access of its own to it, because the
// operator, not the caller, chose the check. For the same reason it is
// exempt from budget and token admission and from the caller's RPM
// (guardrailModerationCall).
const moderationChunkChars = 20000
const moderationMaxChunks = 10

// requestID is the derived ID of the internal call: <id>.guardrail on input,
// <id>.guardrail-output on output.
func (s *Server) checkModeration(ctx context.Context, g config.Guardrail, text string, caller *config.Key, requestID string) (int, []string, error) {
	if caller == nil {
		return 0, nil, errors.New("moderation guardrail needs an authenticated caller")
	}
	parts := chunks(text, moderationChunkChars)
	if len(parts) > moderationMaxChunks {
		return 0, nil, fmt.Errorf("%w: the moderation guardrail", errGuardrailTextTooLarge)
	}
	narrowed := *caller
	narrowed.AllowedModels = []string{g.Provider.Model}
	narrowed.Scopes = []string{"route:moderations"}
	narrowed.GuardrailCall = true
	body, _ := json.Marshal(map[string]any{"model": g.Provider.Model, "input": parts})
	// Moderation requests are not themselves inspected by guardrails
	// (applyGuardrails skips the capability), so this cannot recurse.
	// A helper call: the gateway's own check, billed to
	// the caller's team.
	rec := s.internalCall(asHelper(ctx, evaltypes.HelperGuardrail, requestIDFrom(ctx)), http.MethodPost, "/v1/moderations", body, &narrowed, requestID)
	if rec.Code != http.StatusOK {
		return 0, nil, fmt.Errorf("moderation status %d", rec.Code)
	}
	var res struct {
		Results []struct {
			// Mistral sends no flagged; its flags are the categories.
			Flagged    *bool              `json:"flagged"`
			Categories map[string]bool    `json:"categories"`
			Scores     map[string]float64 `json:"category_scores"`
		} `json:"results"`
	}
	if json.Unmarshal(rec.Body.Bytes(), &res) != nil || len(res.Results) != len(parts) {
		return 0, nil, errors.New("moderation response does not match the input")
	}
	findings := 0
	var labels []string
	for _, r := range res.Results {
		if len(g.Provider.Categories) == 0 && g.Provider.ScoreThreshold == 0 {
			flagged := r.Flagged != nil && *r.Flagged
			for name, on := range r.Categories {
				flagged = flagged || r.Flagged == nil && on
				if on {
					labels = append(labels, name)
				}
			}
			if flagged {
				findings++
			}
			continue
		}
		names := g.Provider.Categories
		if len(names) == 0 {
			for name := range r.Scores {
				names = append(names, name)
			}
		}
		for _, name := range names {
			if g.Provider.ScoreThreshold > 0 && r.Scores[name] >= g.Provider.ScoreThreshold || g.Provider.ScoreThreshold == 0 && r.Categories[name] {
				findings++
				labels = append(labels, name)
			}
		}
	}
	return findings, labels, nil
}

// Bedrock Guardrails: ApplyGuardrail on the request text, signed
// by one of the gateway's bedrock connections. Only BLOCKED policy actions
// block; ANONYMIZED ones are not applied here (this slot only blocks), so
// masking stays with the local detectors or Presidio.
const bedrockGuardrailMaxChars = 100000

// The source is INPUT for the request and OUTPUT for an answer: a Bedrock
// guardrail applies its policies to each separately.
func (s *Server) checkBedrockGuardrail(ctx context.Context, g config.Guardrail, text string, output bool) (int, []string, error) {
	if len([]rune(text)) > bedrockGuardrailMaxChars {
		return 0, nil, fmt.Errorf("%w: the Bedrock guardrail", errGuardrailTextTooLarge)
	}
	var p *config.Provider
	c := s.config.Load()
	for i := range c.Providers {
		if c.Providers[i].ID == g.Provider.Connection && c.Providers[i].Protocol == "bedrock" {
			p = &c.Providers[i]
		}
	}
	if p == nil {
		return 0, nil, errors.New("bedrock guardrail connection is not configured")
	}
	source := "INPUT"
	if output {
		source = "OUTPUT"
	}
	body, _ := json.Marshal(map[string]any{"source": source, "content": []any{map[string]any{"text": map[string]string{"text": text}}}})
	url := strings.TrimRight(p.BaseURL, "/") + "/guardrail/" + g.Provider.GuardrailID + "/version/" + g.Provider.Version() + "/apply"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	corekit.PropagateTrace(ctx, req)
	if err := s.authorizeUpstream(ctx, req, p, body); err != nil {
		return 0, nil, err
	}
	client := *s.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, nil, fmt.Errorf("bedrock guardrail status %d", resp.StatusCode)
	}
	// The top-level action is GUARDRAIL_INTERVENED for anonymization too;
	// only BLOCKED policy actions decide.
	var res struct {
		Assessments json.RawMessage `json:"assessments"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&res); err != nil {
		return 0, nil, err
	}
	var assessments any
	_ = json.Unmarshal(res.Assessments, &assessments)
	var labels []string
	return countBlocked(assessments, &labels), labels, nil
}

// countBlocked counts policy findings whose action is BLOCKED anywhere in
// the assessments (topics, content filters, words, PII, regexes,
// grounding), whatever policies the guardrail has.
// The policy entry's type (VIOLENCE, PROMPT_ATTACK, EMAIL...) or name is its
// label.
func countBlocked(v any, labels *[]string) int {
	n := 0
	switch t := v.(type) {
	case map[string]any:
		if t["action"] == "BLOCKED" {
			n++
			if label, ok := t["type"].(string); ok {
				*labels = append(*labels, label)
			} else if label, ok := t["name"].(string); ok {
				*labels = append(*labels, label)
			}
		}
		for _, child := range t {
			n += countBlocked(child, labels)
		}
	case []any:
		for _, child := range t {
			n += countBlocked(child, labels)
		}
	}
	return n
}

// Generic guardrail API: any service that takes the request texts
// at its endpoint and answers an action. POST {endpoint} with the texts;
// action BLOCKED blocks. GUARDRAIL_INTERVENED rewrites are advice unless the
// guardrail sets apply_redactions: then its texts replace the
// ones sent, on input and on a non-streaming answer (genericRedactions). An
// answer is bounded to genericGuardrailMaxChars, like the other
// services, so an oversized answer is a known limit and not a service
// failure that on_error: allow would let through; request text keeps no
// bound.
const genericGuardrailMaxChars = 100000

// genericRedactionSlack bounds how much a returned text may grow: twice the
// text sent plus this many bytes (a placeholder longer than a short value).
const genericRedactionSlack = 4096

// errGenericRedaction: an apply_redactions answer that cannot replace the
// texts sent (missing, another count, not strings, too large). It is a
// service failure, so on_error decides.
var errGenericRedaction = errors.New("guardrail API redaction does not match the texts sent")

// genericVerdict is a service answer. texts holds the validated
// replacements when the guardrail applies redactions and the service
// changed changed of them; otherwise it is nil.
type genericVerdict struct {
	blocked bool
	texts   []string
	changed int
}

// checkGenericGuardrail adapts the service to the block-only paths
// (streamed windows, monitors, compliance runs): a redaction the guardrail
// would apply counts as a finding there, because those paths cannot
// rewrite what they checked, and letting the original through would undo
// the policy.
func (s *Server) checkGenericGuardrail(ctx context.Context, g config.Guardrail, texts []string, call guardCall) (int, []string, error) {
	v, err := s.genericGuardrailVerdict(ctx, g, texts, call)
	switch {
	case err != nil:
		return 0, nil, err
	case v.blocked:
		return 1, nil, nil
	case v.changed > 0:
		return 1, []string{"redaction"}, nil
	}
	return 0, nil, nil
}

// genericRedactions is the enforcing input and output path of a guardrail
// that applies redactions: the deadline and the empty-text rule of
// checkSafetyVerdict, then the full verdict.
func (s *Server) genericRedactions(ctx context.Context, g config.Guardrail, texts []string, call guardCall) (genericVerdict, error) {
	if strings.TrimSpace(strings.Join(texts, "\n")) == "" {
		return genericVerdict{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, g.Provider.CheckTimeout())
	defer cancel()
	return s.genericGuardrailVerdict(ctx, g, texts, call)
}

func (s *Server) genericGuardrailVerdict(ctx context.Context, g config.Guardrail, texts []string, call guardCall) (genericVerdict, error) {
	metadata := map[string]string{}
	if call.team != "" {
		metadata["user_api_key_team_id"] = call.team
	}
	if call.endUser != "" {
		metadata["user_api_key_end_user_id"] = call.endUser
	}
	if call.caller != nil {
		metadata["user_api_key_alias"] = call.caller.ID
	}
	inputType := "request"
	if call.output() {
		inputType = "response"
	}
	total, allowed := 0, 0
	for _, t := range texts {
		total += len([]rune(t))
		allowed += 2*len(t) + genericRedactionSlack
	}
	if call.output() && total > genericGuardrailMaxChars {
		return genericVerdict{}, fmt.Errorf("%w: the generic guardrail API", errGuardrailTextTooLarge)
	}
	payload := map[string]any{"input_type": inputType, "texts": texts, "request_data": metadata, "model": call.alias, "call_id": call.requestID, "trace_id": call.traceID}
	if len(g.Provider.Params) > 0 {
		payload["additional_provider_specific_params"] = g.Provider.Params
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.Provider.Endpoint, bytes.NewReader(body))
	if err != nil {
		return genericVerdict{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	corekit.PropagateTrace(ctx, req)
	if g.Provider.APIKeyEnv != "" {
		req.Header.Set("x-api-key", config.Secret(g.Provider.APIKeyEnv))
	}
	client := *s.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return genericVerdict{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return genericVerdict{}, fmt.Errorf("guardrail API status %d", resp.StatusCode)
	}
	var res struct {
		Action string `json:"action"`
		// Read only when the guardrail applies redactions, so a service
		// whose texts field has another shape keeps working without it.
		Texts json.RawMessage `json:"texts"`
	}
	// An answer that echoes the texts back may be as long as they are, JSON
	// escaping included (up to six bytes a character): the bound grows with
	// what was sent, so a long request cannot cut the answer into an error
	// that on_error: allow would let through unredacted.
	limit := int64(4 << 20)
	if g.Provider.ApplyRedactions {
		limit += 6 * int64(allowed)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, limit)).Decode(&res); err != nil {
		return genericVerdict{}, err
	}
	switch res.Action {
	case "BLOCKED":
		return genericVerdict{blocked: true}, nil
	case "NONE":
		return genericVerdict{}, nil
	case "GUARDRAIL_INTERVENED":
		if !g.Provider.ApplyRedactions {
			return genericVerdict{}, nil
		}
		return genericReplacements(texts, res.Texts)
	}
	return genericVerdict{}, errors.New("guardrail API answered an unknown action")
}

// genericReplacements validates a redaction: one JSON string per text sent,
// in the same order, each at most twice its original plus the slack.
func genericReplacements(sent []string, raw json.RawMessage) (genericVerdict, error) {
	var answer []json.RawMessage
	if json.Unmarshal(raw, &answer) != nil || len(answer) != len(sent) {
		return genericVerdict{}, errGenericRedaction
	}
	v := genericVerdict{texts: make([]string, len(sent))}
	for i, raw := range answer {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &v.texts[i]) != nil || len(v.texts[i]) > 2*len(sent[i])+genericRedactionSlack {
			return genericVerdict{}, errGenericRedaction
		}
		if v.texts[i] != sent[i] {
			v.changed++
		}
	}
	if v.changed == 0 {
		v.texts = nil
	}
	return v, nil
}

// Lakera Guard: POST {endpoint}/v2/guard with the request texts as
// user messages and the breakdown, under the policy of project_id. flagged
// blocks; each detector that fired is a finding, at least one.
const lakeraMaxChars = 100000

// On output the answer goes as assistant messages, the role Lakera screens
// model output under.
func (s *Server) checkLakera(ctx context.Context, g config.Guardrail, texts []string, output bool) (int, []string, error) {
	role := "user"
	if output {
		role = "assistant"
	}
	total := 0
	messages := make([]map[string]string, 0, len(texts))
	for _, t := range texts {
		if strings.TrimSpace(t) == "" {
			continue
		}
		total += len([]rune(t))
		messages = append(messages, map[string]string{"role": role, "content": t})
	}
	if len(messages) == 0 {
		return 0, nil, nil
	}
	if total > lakeraMaxChars {
		return 0, nil, fmt.Errorf("%w: the Lakera guardrail", errGuardrailTextTooLarge)
	}
	payload := map[string]any{"messages": messages, "breakdown": true}
	if g.Provider.ProjectID != "" {
		payload["project_id"] = g.Provider.ProjectID
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.Provider.LakeraEndpoint()+"/v2/guard", bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+config.Secret(g.Provider.APIKeyEnv))
	corekit.PropagateTrace(ctx, req)
	client := *s.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, nil, fmt.Errorf("lakera status %d", resp.StatusCode)
	}
	var res struct {
		Flagged   *bool `json:"flagged"`
		Breakdown []struct {
			Detected bool   `json:"detected"`
			Type     string `json:"detector_type"`
		} `json:"breakdown"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&res); err != nil || res.Flagged == nil {
		return 0, nil, errors.New("lakera answer has no flagged verdict")
	}
	if !*res.Flagged {
		return 0, nil, nil
	}
	findings := 0
	var labels []string
	for _, b := range res.Breakdown {
		if b.Detected {
			findings++
			labels = append(labels, b.Type)
		}
	}
	return max(findings, 1), labels, nil
}
