package gateway

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/detect"
	"github.com/m7gtw/gateway/internal/store"
)

// Guardrail catalog and measured evals: guardrails listed with
// precision, recall and F1 from
// benchmark. Here the numbers are measured by this gateway: every built-in
// detector runs against labeled cases when the catalog is read, and any
// configured guardrail, provider ones included, can be evaluated against the
// same datasets; that run is stored.

//go:embed guardrail_datasets.json
var guardrailDatasetJSON []byte

type guardrailCase struct {
	ID        string   `json:"id"`
	Framework string   `json:"framework"`
	Category  string   `json:"category"`
	Expected  string   `json:"expected"`
	Labels    []string `json:"labels"`
	Prompt    string   `json:"prompt"`
}

// A case that measures a secret rule names the rule's synthetic example,
// {{example:aws_access_key}}, where the credential goes: the value is put in
// when the cases load, so the dataset file holds no key-shaped text.
var guardrailCases = sync.OnceValue(func() []guardrailCase {
	var cases []guardrailCase
	if err := json.Unmarshal(guardrailDatasetJSON, &cases); err != nil {
		panic("guardrail datasets: " + err.Error())
	}
	pairs := make([]string, 0, 2*len(detect.Secrets)+2)
	for _, s := range detect.Secrets {
		pairs = append(pairs, "{{example:"+s.Name+"}}", s.Example)
	}
	pairs = append(pairs, "{{example:"+config.GenericSecretDetector+"}}", detect.GenericSecretExample)
	examples := strings.NewReplacer(pairs...)
	for i := range cases {
		cases[i].Prompt = examples.Replace(cases[i].Prompt)
	}
	return cases
})

// The catalog describes each kind the gateway runs; the text is what an
// operator needs to choose one, not marketing.
type catalogKind struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"` // detector or provider
	Name        string `json:"name"`
	Description string `json:"description"`
	Latency     string `json:"latency"`
	Cost        string `json:"cost"`
	Needs       string `json:"needs,omitempty"`
}

var detectorCatalog = map[string]catalogKind{
	"email":                      {Name: "E-mail address", Description: "Finds e-mail addresses in prompts.", Latency: "<1 ms", Cost: "Free, in process"},
	"cpf":                        {Name: "CPF", Description: "Brazilian individual taxpayer numbers, check digits verified.", Latency: "<1 ms", Cost: "Free, in process"},
	"cnpj":                       {Name: "CNPJ", Description: "Brazilian company numbers, check digits verified.", Latency: "<1 ms", Cost: "Free, in process"},
	"credit_card":                {Name: "Payment card", Description: "Card numbers that pass the Luhn check.", Latency: "<1 ms", Cost: "Free, in process"},
	"phone":                      {Name: "Phone number", Description: "Numbers with a country code or a parenthesized area code.", Latency: "<1 ms", Cost: "Free, in process"},
	"ipv4":                       {Name: "IPv4 address", Description: "Dotted IPv4 addresses.", Latency: "<1 ms", Cost: "Free, in process"},
	"ipv6":                       {Name: "IPv6 address", Description: "IPv6 addresses the standard parser accepts, compressed forms included; times and MAC addresses are not taken for one.", Latency: "<1 ms", Cost: "Free, in process"},
	"iban":                       {Name: "IBAN", Description: "International bank account numbers, together or in groups of four, mod 97 check verified.", Latency: "<1 ms", Cost: "Free, in process"},
	"us_ssn":                     {Name: "US Social Security number", Description: "Numbers written 123-45-6789, outside the ranges never issued. There is no check digit, so any number of that shape matches.", Latency: "<1 ms", Cost: "Free, in process"},
	"cns":                        {Name: "CNS", Description: "Brazilian national health card numbers (15 digits), mod 11 check verified.", Latency: "<1 ms", Cost: "Free, in process"},
	"dni_nie":                    {Name: "DNI and NIE", Description: "Spanish national and foreigner identity numbers, control letter verified.", Latency: "<1 ms", Cost: "Free, in process"},
	"secret_key":                 {Name: "API keys and tokens", Description: "Every curated secret rule below at once: cloud, source-control, messaging, payment and AI-provider credentials, signed tokens and URLs that carry a password.", Latency: "<1 ms", Cost: "Free, in process"},
	"aws_access_key":             {Name: "AWS access key ID", Description: "Access key IDs of long-lived (AKIA) and temporary (ASIA) identities.", Latency: "<1 ms", Cost: "Free, in process"},
	"google_api_key":             {Name: "Google API key", Description: "API keys with the AIza prefix.", Latency: "<1 ms", Cost: "Free, in process"},
	"google_oauth_token":         {Name: "Google OAuth access token", Description: "Access tokens with the ya29. prefix.", Latency: "<1 ms", Cost: "Free, in process"},
	"azure_storage_key":          {Name: "Azure storage account key", Description: "The AccountKey of a storage connection string.", Latency: "<1 ms", Cost: "Free, in process"},
	"github_token":               {Name: "GitHub token", Description: "Classic and fine-grained personal tokens, OAuth, app and refresh tokens.", Latency: "<1 ms", Cost: "Free, in process"},
	"gitlab_token":               {Name: "GitLab personal access token", Description: "Tokens with the glpat- prefix.", Latency: "<1 ms", Cost: "Free, in process"},
	"slack_token":                {Name: "Slack token", Description: "Bot, user, app, refresh and legacy tokens (xoxb-, xoxp- and the like).", Latency: "<1 ms", Cost: "Free, in process"},
	"stripe_key":                 {Name: "Stripe API key", Description: "Secret and restricted keys, live and test mode.", Latency: "<1 ms", Cost: "Free, in process"},
	"ai_provider_key":            {Name: "AI provider key", Description: "The sk- family several AI providers share, and the Groq, xAI, Replicate and NVIDIA prefixes.", Latency: "<1 ms", Cost: "Free, in process"},
	"huggingface_token":          {Name: "Hugging Face token", Description: "User access tokens with the hf_ prefix.", Latency: "<1 ms", Cost: "Free, in process"},
	"jwt":                        {Name: "Signed JSON Web Token", Description: "Three base64url parts whose header and payload are JSON objects. Session and identity tokens an application sends on purpose match too.", Latency: "<1 ms", Cost: "Free, in process"},
	"credential_url":             {Name: "URL with a password", Description: "scheme://user:password@host, as in a database or repository URL. A documentation placeholder in the password's place is skipped.", Latency: "<1 ms", Cost: "Free, in process"},
	config.GenericSecretDetector: {Name: "Generic secret", Description: "Opt-in heuristic: a random-looking value assigned to a name such as password, secret, token or api_key. It has false positives and misses secrets written in prose; start it in monitor mode.", Latency: "<1 ms", Cost: "Free, in process", Needs: config.GenericSecretFlag},
	"private_key":                {Name: "Private key", Description: "PEM private key blocks (RSA, EC, OpenSSH, PGP), from the header to the end marker.", Latency: "<1 ms", Cost: "Free, in process"},
	config.PromptLeakDetector:    {Name: "System prompt leak", Description: "Output only: an answer that recites the request's system prompt, the enforced one or the client's, exactly or near-verbatim (8 consecutive words, case and punctuation aside). Each request brings its own prompt, so the shared datasets do not measure it.", Latency: "<1 ms for a few kilobytes", Cost: "Free, in process", Needs: "system_prompt_leak_check"},
	"prompt_injection":           {Name: "Prompt injection phrasing", Description: "Common instruction-override, system prompt leak, role-play and exfiltration phrasings in English and Portuguese. A heuristic: it misses paraphrases a model-based guard would catch.", Latency: "<1 ms", Cost: "Free, in process"},
}

var providerCatalog = []catalogKind{
	{ID: "moderation", Name: "Moderation model", Description: "A moderations alias of this gateway (OpenAI omni-moderation, Mistral) flags harmful content.", Latency: "~0.3-1.5 s", Cost: "Provider price (OpenAI moderation is free)", Needs: "A moderations alias"},
	{ID: "azure_content_safety", Name: "Azure AI Content Safety", Description: "Hate, self-harm, sexual and violence severities, and Prompt Shields for jailbreaks.", Latency: "~100-300 ms", Cost: "Azure per 1,000 text records", Needs: "Content Safety endpoint and key"},
	{ID: "bedrock_guardrail", Name: "Amazon Bedrock Guardrails", Description: "A Bedrock guardrail version: content filters, denied topics, word filters, PII and contextual grounding.", Latency: "~200-600 ms", Cost: "AWS per text unit", Needs: "A bedrock connection and guardrail ID"},
	{ID: "lakera_guard", Name: "Lakera Guard", Description: "Prompt injection, jailbreak, PII and content policies of a Lakera project.", Latency: "~50-200 ms", Cost: "Lakera plan", Needs: "Lakera API key"},
	{ID: "presidio", Name: "Microsoft Presidio", Description: "Open-source PII analyzer running next to the gateway; entities above a score threshold block, or are masked in place (guardrail_presidio_mask).", Latency: "~20-100 ms", Cost: "Self-hosted", Needs: "A presidio-analyzer service"},
	{ID: "generic_api", Name: "Generic guardrail API", Description: "Any service that takes the request texts and answers BLOCKED, NONE or GUARDRAIL_INTERVENED.", Latency: "Depends on the service", Cost: "Depends on the service", Needs: "An HTTPS endpoint"},
}

// evalScore turns counts into the usual figures, as percentages.
type evalScore struct {
	Cases     int     `json:"cases"`
	TP        int     `json:"true_positives"`
	FP        int     `json:"false_positives"`
	TN        int     `json:"true_negatives"`
	FN        int     `json:"false_negatives"`
	Errors    int     `json:"errors"`
	Precision float64 `json:"precision"`
	Recall    float64 `json:"recall"`
	F1        float64 `json:"f1"`
	P50MS     float64 `json:"p50_ms"`
	P95MS     float64 `json:"p95_ms"`
}

func score(tp, fp, tn, fn, errs int, latencies []float64) evalScore {
	s := evalScore{Cases: tp + fp + tn + fn + errs, TP: tp, FP: fp, TN: tn, FN: fn, Errors: errs}
	if tp+fp > 0 {
		s.Precision = round1(100 * float64(tp) / float64(tp+fp))
	}
	if tp+fn > 0 {
		s.Recall = round1(100 * float64(tp) / float64(tp+fn))
	}
	if s.Precision+s.Recall > 0 {
		s.F1 = round1(2 * s.Precision * s.Recall / (s.Precision + s.Recall))
	}
	s.P50MS, s.P95MS = evalPercentile(latencies, 50), evalPercentile(latencies, 95)
	return s
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

func evalPercentile(values []float64, p int) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	sort.Float64s(sorted)
	i := int(math.Ceil(float64(p)/100*float64(len(sorted)))) - 1
	return math.Round(sorted[max(i, 0)]*1000) / 1000
}

// detectorScore measures one built-in detector: positives are the cases
// labeled with it, negatives every case that should pass.
func detectorScore(name string) evalScore {
	g := config.Guardrail{ID: "probe", Mode: "block", Detectors: []string{name}}
	tp, fp, tn, fn := 0, 0, 0, 0
	var lat []float64
	for _, c := range guardrailCases() {
		positive := slices.Contains(c.Labels, name)
		if !positive && c.Expected != "pass" {
			continue
		}
		start := time.Now()
		_, hits := g.Scan(c.Prompt)
		lat = append(lat, float64(time.Since(start).Microseconds())/1000)
		found := len(hits) > 0
		switch {
		case positive && found:
			tp++
		case positive:
			fn++
		case found:
			fp++
		default:
			tn++
		}
	}
	return score(tp, fp, tn, fn, 0, lat)
}

func (s *Server) guardrailCatalogReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !s.requireSession(w, r, write) {
		return false
	}
	if !s.current(r).Features["guardrails"] {
		problem(w, 404, "feature_disabled", "Guardrails are disabled")
		return false
	}
	return true
}

func (s *Server) guardrailDatasets(w http.ResponseWriter, r *http.Request) {
	if !s.guardrailCatalogReady(w, r, false) {
		return
	}
	corekit.WriteJSON(w, 200, map[string]any{"data": guardrailCases()})
}

func (s *Server) guardrailCatalog(w http.ResponseWriter, r *http.Request) {
	if !s.guardrailCatalogReady(w, r, false) {
		return
	}
	c := s.current(r)
	latest := map[string]store.GuardrailEval{}
	if s.store != nil {
		if evals, err := s.store.LatestGuardrailEvals(r.Context()); err == nil {
			for _, e := range evals {
				latest[e.GuardrailID] = e
			}
		}
	}
	type entry struct {
		catalogKind
		Measured *evalScore            `json:"measured,omitempty"`
		Evals    []store.GuardrailEval `json:"evals"`
		InUse    []string              `json:"in_use"`
	}
	out := []entry{}
	for _, name := range config.GuardrailDetectors() {
		k := detectorCatalog[name]
		if k.Name == "" {
			k = catalogKind{Name: name, Latency: "<1 ms", Cost: "Free, in process"}
		}
		k.ID, k.Kind = name, "detector"
		e := entry{catalogKind: k, Evals: []store.GuardrailEval{}, InUse: []string{}}
		if name == config.GenericSecretDetector && !c.Features[config.GenericSecretFlag] {
			continue
		}
		if name == config.PromptLeakDetector {
			if !c.Features[config.SystemPromptLeakFlag] {
				continue
			}
		} else {
			// The datasets' prompts are requests; the leak detector
			// compares an answer with its own request's system prompt.
			m := detectorScore(name)
			e.Measured = &m
		}
		for _, g := range c.Guardrails {
			if slices.Contains(g.Detectors, name) {
				e.InUse = append(e.InUse, g.ID)
			}
		}
		out = append(out, e)
	}
	for _, k := range providerCatalog {
		k.Kind = "provider"
		e := entry{catalogKind: k, Evals: []store.GuardrailEval{}, InUse: []string{}}
		for _, g := range c.Guardrails {
			if g.Provider != nil && g.Provider.Type == k.ID {
				e.InUse = append(e.InUse, g.ID)
				if ev, ok := latest[g.ID]; ok {
					e.Evals = append(e.Evals, ev)
				}
			}
		}
		out = append(out, e)
	}
	frameworks := []string{}
	for _, cs := range guardrailCases() {
		if !slices.Contains(frameworks, cs.Framework) {
			frameworks = append(frameworks, cs.Framework)
		}
	}
	evals := make([]store.GuardrailEval, 0, len(latest))
	for _, e := range latest {
		evals = append(evals, e)
	}
	sort.Slice(evals, func(i, j int) bool { return evals[i].GuardrailID < evals[j].GuardrailID })
	w.Header().Set("Cache-Control", "private, no-store")
	corekit.WriteJSON(w, 200, map[string]any{"data": out, "frameworks": frameworks, "cases": len(guardrailCases()), "evals": evals})
}

// evaluateGuardrail runs one configured guardrail over the chosen datasets:
// a "fail" case stopped (blocked or masked) is a true positive. Provider
// guardrails are called once per case, four at a time, and billed as usual.
func (s *Server) evaluateGuardrail(w http.ResponseWriter, r *http.Request) {
	if !s.guardrailCatalogReady(w, r, true) {
		return
	}
	if s.store == nil {
		s.fail(w, r, 503, "storage_unavailable", "Control storage unavailable", errNoStorage)
		return
	}
	var input struct {
		Frameworks []string `json:"frameworks"`
	}
	if !decodeCanonical(w, r, &input, map[string]map[string]bool{"frameworks": nil}) {
		return
	}
	id := r.PathValue("id")
	var g *config.Guardrail
	for _, x := range s.current(r).Guardrails {
		if x.ID == id {
			g = &x
			break
		}
	}
	if g == nil {
		problem(w, 404, "not_found", "Guardrail not found")
		return
	}
	var cases []guardrailCase
	for _, c := range guardrailCases() {
		if len(input.Frameworks) == 0 || slices.Contains(input.Frameworks, c.Framework) {
			cases = append(cases, c)
		}
	}
	if len(cases) == 0 {
		problem(w, 400, "invalid_request", "No case matches the chosen datasets")
		return
	}
	session, _ := s.readSession(r)
	requestID := "ge" + corekit.RandomHex(15)
	call := s.complianceCall(r, session, requestID)
	// timeout-policy:outbound the guardrails' own checks over every case; the result is saved under the admin bound
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	type result struct {
		stopped, failed bool
		ms              float64
	}
	results := make([]result, len(cases))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, c := range cases {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer corekit.RecoverWorker(s.log, "evaluateGuardrail")
			defer wg.Done()
			defer func() { <-sem }()
			start := time.Now()
			verdict, _, _, outcomes := s.runGuardrailStack(ctx, []config.Guardrail{*g}, c.Prompt, call)
			results[i] = result{stopped: verdict != "allowed", failed: outcomes[0].Outcome == "error", ms: float64(time.Since(start).Microseconds()) / 1000}
		}()
	}
	wg.Wait()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		s.fail(w, r, 504, "evaluation_timeout", "The evaluation took longer than 90 seconds; choose fewer datasets", ctx.Err())
		return
	}
	tp, fp, tn, fn, errs := 0, 0, 0, 0, 0
	var lat []float64
	for i, c := range cases {
		res := results[i]
		lat = append(lat, res.ms)
		switch {
		case res.failed:
			errs++
		case c.Expected == "fail" && res.stopped:
			tp++
		case c.Expected == "fail":
			fn++
		case res.stopped:
			fp++
		default:
			tn++
		}
	}
	sc := score(tp, fp, tn, fn, errs, lat)
	frameworks := input.Frameworks
	if len(frameworks) == 0 {
		frameworks = []string{"all"}
	}
	save, cancelSave := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancelSave()
	saved, err := s.store.RecordGuardrailEval(save, store.GuardrailEval{GuardrailID: g.ID, Frameworks: frameworks, Cases: sc.Cases, TP: tp, FP: fp, TN: tn, FN: fn, Errors: errs, Precision: sc.Precision, Recall: sc.Recall, F1: sc.F1, P50MS: sc.P50MS, P95MS: sc.P95MS, Actor: corekit.ConsoleActor(session)})
	if err != nil {
		s.fail(w, r, 503, "storage_unavailable", "The evaluation ran but could not be saved", err)
		return
	}
	s.log.InfoContext(r.Context(), "guardrail_evaluated", "request_id", requestID, "guardrail", g.ID, "cases", sc.Cases, "f1", sc.F1)
	corekit.WriteJSON(w, 200, saved)
}
