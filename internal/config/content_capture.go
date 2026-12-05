package config

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// Content capture: an operator opt-in that stores, encrypted, the
// request and/or response bodies of a team's inference requests for audit.
// The flag alone captures nothing: a team needs a policy, from this YAML or
// from the console, and reading needs an explicit per-user grant.

// ContentCaptureConfig is the YAML base of the per-team capture policies.
// Console overrides (PostgreSQL) replace a team's entry; removing the
// override returns to this one.
type ContentCaptureConfig struct {
	Policies []ContentCapturePolicy `yaml:"policies"`
	// Redaction is the detection service of the strict redaction level
	// (stored_content_redaction). Empty means no service: strict
	// policies are refused at validation.
	Redaction ContentRedactionService `yaml:"redaction" json:"redaction,omitzero"`
}

// ContentRedactionService is an HTTP service that finds names, addresses
// and other entities the local detectors cannot. It speaks the
// analyzer contract of Microsoft Presidio: POST {text, language} and an
// answer of [{entity_type, start, end, score}], so the reference sidecar,
// a Presidio analyzer or any compatible service can serve it.
type ContentRedactionService struct {
	// URL is the analyze endpoint, for example http://pii-detector:8080/analyze.
	URL string `yaml:"url" json:"url,omitempty"`
	// TimeoutMS bounds one call; default 5000.
	TimeoutMS int `yaml:"timeout_ms" json:"timeout_ms,omitempty"`
	// Threshold is the lowest score kept, in (0, 1]; default 0.5.
	Threshold float64 `yaml:"threshold" json:"threshold,omitempty"`
	// Language is sent with every call; default "auto", which the reference
	// sidecar reads as multilingual.
	Language string `yaml:"language" json:"language,omitempty"`
}

// Defaults of ContentRedactionService.
const (
	ContentRedactionDefaultTimeoutMS = 5000
	ContentRedactionDefaultThreshold = 0.5
	ContentRedactionDefaultLanguage  = "auto"
)

// Effective fills the defaults.
func (s ContentRedactionService) Effective() ContentRedactionService {
	if s.TimeoutMS == 0 {
		s.TimeoutMS = ContentRedactionDefaultTimeoutMS
	}
	if s.Threshold == 0 {
		s.Threshold = ContentRedactionDefaultThreshold
	}
	if s.Language == "" {
		s.Language = ContentRedactionDefaultLanguage
	}
	return s
}

// Validate checks the service block.
func (s ContentRedactionService) Validate() error {
	if s.URL != "" {
		u, err := url.Parse(s.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return errors.New("content_capture.redaction.url must be an http or https URL without credentials")
		}
	}
	if s.TimeoutMS < 0 || s.TimeoutMS > 60000 {
		return errors.New("content_capture.redaction.timeout_ms must be between 1 and 60000")
	}
	if s.Threshold < 0 || s.Threshold > 1 {
		return errors.New("content_capture.redaction.threshold must be in (0, 1]")
	}
	if s.Language != "" && !contentRedactionLanguage.MatchString(s.Language) {
		return errors.New("content_capture.redaction.language must be auto or a language code such as pt or en")
	}
	return nil
}

// ContentRedaction is one team's redaction of what its records store:
// the provider still receives the request as sent; the record, and
// everything that reads it, gets typed markers numbered per record.
type ContentRedaction struct {
	// Level is off, essential (the local detectors) or strict (the local
	// detectors and then the detection service). Empty is essential when
	// stored_content_redaction is on.
	Level string `yaml:"level" json:"level,omitempty"`
	// Entities narrows the redaction to some entity types; empty is every
	// type of the level.
	Entities []string `yaml:"entities" json:"entities,omitempty"`
	// Allow lists RE2 patterns whose matches are kept as they are (an order
	// number that looks like a phone, say); at most 50.
	Allow []string `yaml:"allow" json:"allow,omitempty"`
}

// The redaction levels.
const (
	ContentRedactionOff       = "off"
	ContentRedactionEssential = "essential"
	ContentRedactionStrict    = "strict"
)

// ContentRedactionEntities are the entity types a policy may name: the
// local detectors' and the detection service's.
var ContentRedactionEntities = []string{
	"EMAIL_ADDRESS", "PHONE_NUMBER", "CREDIT_CARD", "IBAN_CODE", "IP_ADDRESS",
	"BR_CPF", "BR_CNPJ", "BR_CNS", "US_SSN", "ES_NIF", "SECRET",
	"PERSON", "LOCATION", "PASSPORT", "ID_NUMBER",
}

const contentRedactionMaxAllow = 50

var contentRedactionLanguage = lazyregexp.New(`^(auto|[a-z]{2}(-[A-Z]{2})?)$`)

// EffectiveLevel is the level a normalized policy applies.
func (r ContentRedaction) EffectiveLevel() string {
	if r.Level == "" {
		return ContentRedactionEssential
	}
	return r.Level
}

// Validate checks the redaction block of a policy.
func (r ContentRedaction) Validate() error {
	switch r.Level {
	case "", ContentRedactionOff, ContentRedactionEssential, ContentRedactionStrict:
	default:
		return errors.New("content_capture.policies[].redaction.level must be off, essential or strict")
	}
	seen := map[string]bool{}
	for _, e := range r.Entities {
		if !slices.Contains(ContentRedactionEntities, e) || seen[e] {
			return fmt.Errorf("content_capture.policies[].redaction.entities lists distinct types among %s", strings.Join(ContentRedactionEntities, ", "))
		}
		seen[e] = true
	}
	if len(r.Allow) > contentRedactionMaxAllow {
		return fmt.Errorf("content_capture.policies[].redaction.allow takes at most %d patterns", contentRedactionMaxAllow)
	}
	for _, a := range r.Allow {
		if a == "" || len(a) > 256 {
			return errors.New("content_capture.policies[].redaction.allow patterns are 1 to 256 characters")
		}
		if _, err := regexp.Compile(a); err != nil {
			return fmt.Errorf("content_capture.policies[].redaction.allow: %v", err)
		}
	}
	return nil
}

// ContentCapturePolicy says what one team captures. Keys and Models narrow
// it to some key IDs or model aliases (the name the client sent); empty
// means every key and every model of the team.
type ContentCapturePolicy struct {
	Team    string `yaml:"team" json:"team"`
	Capture string `yaml:"capture" json:"capture"`
	// SampleRate is a pointer so that an explicit 0 is refused instead of
	// being read as "omitted" and turned into the default of every request.
	SampleRate    *float64 `yaml:"sample_rate" json:"sample_rate"`
	RetentionDays int      `yaml:"retention_days" json:"retention_days"`
	MaxBytes      int      `yaml:"max_bytes" json:"max_bytes"`
	Keys          []string `yaml:"keys" json:"keys"`
	Models        []string `yaml:"models" json:"models"`
	Disabled      bool     `yaml:"disabled" json:"disabled"`
	// RequestView, Purposes and Operations take effect with
	// features.content_capture_evaluation; without it a policy captures
	// what the client sent, for audit, on every captured operation, and a
	// policy without the audit purpose captures nothing.
	//
	// RequestView names the copies of the request a record keeps: received
	// (as the client sent it), sent (after the input guardrails masked it)
	// or both. Empty follows the purposes: received for audit alone, sent
	// for evaluation alone, both for the two.
	RequestView string `yaml:"request_view" json:"request_view,omitempty"`
	// Purposes says who may use a record: audit (people with a content:read
	// grant) and evaluation (judges and reviewers, who read only the sent
	// view and the response). Empty is audit.
	Purposes []string `yaml:"purposes" json:"purposes,omitempty"`
	// Operations narrows the policy to some of the captured operations;
	// empty is all of them.
	Operations []string `yaml:"operations" json:"operations,omitempty"`
	// Evaluation narrows the evaluation purpose within what the policy
	// captures: which records judges and evaluation reviewers may read, and
	// for how long. Empty means every record the policy captures, for its
	// whole retention.
	Evaluation ContentEvaluationLimits `yaml:"evaluation" json:"evaluation,omitzero"`
	// Media bounds the images and audio kept beside a record, as
	// attachments, with features.content_capture_media; without
	// the flag it is stored and not applied.
	Media ContentMediaLimits `yaml:"media" json:"media,omitzero"`
	// Identifiers says how the team's organization, team and key
	// IDs may leave the gateway as attribution metadata (today the provider
	// request labels): plain (default, also when empty) or hashed, a keyed
	// digest. It applies whenever the team has a policy, also a disabled
	// one and with content_capture off: it restricts, it never captures.
	Identifiers string `yaml:"identifiers" json:"identifiers,omitempty"`
	// Redaction replaces personal data in what the team's records
	// store with typed markers, with features.stored_content_redaction
	// (Enterprise); without the flag it is stored and not applied.
	Redaction ContentRedaction `yaml:"redaction" json:"redaction,omitzero"`
}

// The values of a policy's identifiers field.
const (
	ContentIdentifiersPlain  = "plain"
	ContentIdentifiersHashed = "hashed"
)

// HashesIdentifiers reports whether the policy forbids sending the team's
// identifiers as they are.
func (p ContentCapturePolicy) HashesIdentifiers() bool {
	return p.Identifiers == ContentIdentifiersHashed
}

// ContentMediaLimits bound the media store of one team's policy. The zero
// value is the documented defaults.
type ContentMediaLimits struct {
	// Disabled keeps the team's media out of the store with the flag on.
	Disabled bool `yaml:"disabled" json:"disabled,omitempty"`
	// MaxItems is how many attachments one record keeps; the rest are
	// named by size and hash only.
	MaxItems int `yaml:"max_items" json:"max_items,omitempty"`
	// MaxItemBytes bounds one attachment, decoded; a larger one is not
	// stored (never cut: half an image is no image).
	MaxItemBytes int `yaml:"max_item_bytes" json:"max_item_bytes,omitempty"`
	// MaxTeamBytes bounds everything the team's records keep at once; when
	// it is reached new records keep no media until older ones expire.
	MaxTeamBytes int64 `yaml:"max_team_bytes" json:"max_team_bytes,omitempty"`
}

// IsZero reports whether no media limit is set.
func (l ContentMediaLimits) IsZero() bool { return l == ContentMediaLimits{} }

// Normalized fills the documented defaults.
func (l ContentMediaLimits) Normalized() ContentMediaLimits {
	if l.MaxItems == 0 {
		l.MaxItems = ContentMediaDefaultMaxItems
	}
	if l.MaxItemBytes == 0 {
		l.MaxItemBytes = ContentMediaDefaultMaxItemBytes
	}
	if l.MaxTeamBytes == 0 {
		l.MaxTeamBytes = ContentMediaDefaultMaxTeamBytes
	}
	return l
}

// The media store's bounds.
const (
	ContentMediaDefaultMaxItems     = 4
	ContentMediaMaxMaxItems         = 16
	ContentMediaDefaultMaxItemBytes = 2 << 20
	ContentMediaMinMaxItemBytes     = 1 << 10
	ContentMediaMaxMaxItemBytes     = 10 << 20
	ContentMediaDefaultMaxTeamBytes = 1 << 30
	ContentMediaMinMaxTeamBytes     = 1 << 20
	ContentMediaMaxMaxTeamBytes     = 100 << 30
)

// ContentEvaluationLimits are the evaluation purpose's own limits. Audit
// keeps the policy's sampling, models, operations and retention; evaluation
// may ask for less of each, never more.
type ContentEvaluationLimits struct {
	// SampleRate is the share of the captured requests that also carry the
	// evaluation purpose, decided by the request ID; nil is all of them.
	SampleRate *float64 `yaml:"sample_rate" json:"sample_rate,omitempty"`
	// RetentionDays is how long evaluation may read a record; 0 is the
	// policy's retention.
	RetentionDays int `yaml:"retention_days" json:"retention_days,omitempty"`
	// Models and Operations keep evaluation to some of the models and
	// operations the policy captures; empty is all of them.
	Models     []string `yaml:"models" json:"models,omitempty"`
	Operations []string `yaml:"operations" json:"operations,omitempty"`
}

// IsZero reports whether no limit is set.
func (l ContentEvaluationLimits) IsZero() bool {
	return l.SampleRate == nil && l.RetentionDays == 0 && len(l.Models) == 0 && len(l.Operations) == 0
}

// Rate is the evaluation sampling rate.
func (l ContentEvaluationLimits) Rate() float64 {
	if l.SampleRate == nil {
		return 1
	}
	return *l.SampleRate
}

// Allows reports whether the limits let evaluation use a captured request
// of this model and operation (the sampling is the caller's).
func (l ContentEvaluationLimits) Allows(model, operation string) bool {
	in := func(list []string, v string) bool {
		if len(list) == 0 {
			return true
		}
		for _, x := range list {
			if x == v {
				return true
			}
		}
		return false
	}
	return in(l.Models, model) && in(l.Operations, operation)
}

// The copies of a request a record may keep, a policy's purposes and the
// operations content capture covers.
const (
	ContentViewReceived      = "received"
	ContentViewSent          = "sent"
	ContentViewBoth          = "both"
	ContentPurposeAudit      = "audit"
	ContentPurposeEvaluation = "evaluation"
	// ContentPurposeAppSpans lets the message content of the
	// team's OTLP-ingested application spans be stored; it captures no
	// inference request.
	ContentPurposeAppSpans = "app_spans"
)

// ContentCaptureOperations are the inference operations content capture
// covers, in the order the documentation lists them.
var ContentCaptureOperations = []string{"chat", "messages", "responses", "generate_content"}

// HasPurpose reports whether a normalized policy names the purpose.
func (p ContentCapturePolicy) HasPurpose(purpose string) bool {
	for _, v := range p.Purposes {
		if v == purpose {
			return true
		}
	}
	return false
}

// KeepsView reports whether a normalized policy keeps the given copy of
// the request (ContentViewReceived or ContentViewSent).
func (p ContentCapturePolicy) KeepsView(view string) bool {
	return p.Capture != "response" && (p.RequestView == view || p.RequestView == ContentViewBoth)
}

// Covers reports whether a normalized policy captures the operation.
func (p ContentCapturePolicy) Covers(operation string) bool {
	for _, v := range p.Operations {
		if v == operation {
			return true
		}
	}
	return false
}

// containsFilter reports whether list holds v.
func containsFilter(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// PlainAudit reports whether a normalized policy means the same with
// content_capture_evaluation off as with it on, apart from the sent view:
// it has the audit purpose, keeps the request as received and covers every
// operation. With the flag off only such a policy captures (the request as
// received, for audit); any other is idle, so turning the flag off never
// stores a copy or an operation the policy was written to leave out.
func (p ContentCapturePolicy) PlainAudit() bool {
	return p.HasPurpose(ContentPurposeAudit) && (p.RequestView == ContentViewReceived || p.RequestView == ContentViewBoth) && len(p.Operations) == len(ContentCaptureOperations)
}

const (
	// ContentCaptureDefaultRetentionDays applies when retention_days is
	// left out: a bounded period, never "forever".
	ContentCaptureDefaultRetentionDays = 30
	ContentCaptureMaxRetentionDays     = 3650
	// ContentCaptureDefaultMaxBytes bounds each side (request, response)
	// of one record; a longer body is cut and flagged truncated.
	ContentCaptureDefaultMaxBytes = 64 << 10
	ContentCaptureMinMaxBytes     = 1 << 10
	ContentCaptureMaxMaxBytes     = 1 << 20
	contentCaptureMaxFilters      = 50
)

var contentCaptureFilterValue = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,199}$`)

// Normalized fills the documented defaults: capture both sides, every
// request, 30 days and 64 KiB per side.
func (p ContentCapturePolicy) Normalized() ContentCapturePolicy {
	if p.Capture == "" {
		p.Capture = "both"
	}
	if p.SampleRate == nil {
		one := 1.0
		p.SampleRate = &one
	} else {
		rate := *p.SampleRate
		p.SampleRate = &rate
	}
	if p.RetentionDays == 0 {
		p.RetentionDays = ContentCaptureDefaultRetentionDays
	}
	if p.MaxBytes == 0 {
		p.MaxBytes = ContentCaptureDefaultMaxBytes
	}
	p.Keys = append([]string{}, p.Keys...)
	p.Models = append([]string{}, p.Models...)
	if len(p.Purposes) == 0 {
		p.Purposes = []string{ContentPurposeAudit}
	} else {
		// A fixed order, so the same policy always reads the same.
		ordered := make([]string, 0, len(p.Purposes))
		for _, known := range []string{ContentPurposeAudit, ContentPurposeEvaluation, ContentPurposeAppSpans} {
			if p.HasPurpose(known) {
				ordered = append(ordered, known)
			}
		}
		for _, v := range p.Purposes {
			if v != ContentPurposeAudit && v != ContentPurposeEvaluation && v != ContentPurposeAppSpans {
				ordered = append(ordered, v)
			}
		}
		p.Purposes = ordered
	}
	if p.RequestView == "" {
		audit, evaluation := p.HasPurpose(ContentPurposeAudit), p.HasPurpose(ContentPurposeEvaluation)
		switch {
		case audit && evaluation:
			p.RequestView = ContentViewBoth
		case evaluation:
			p.RequestView = ContentViewSent
		default:
			p.RequestView = ContentViewReceived
		}
	}
	if len(p.Operations) == 0 {
		p.Operations = append([]string{}, ContentCaptureOperations...)
	} else {
		p.Operations = append([]string{}, p.Operations...)
	}
	if p.Evaluation.SampleRate != nil {
		rate := *p.Evaluation.SampleRate
		p.Evaluation.SampleRate = &rate
	}
	p.Evaluation.Models = append([]string(nil), p.Evaluation.Models...)
	p.Evaluation.Operations = append([]string(nil), p.Evaluation.Operations...)
	p.Redaction.Entities = append([]string(nil), p.Redaction.Entities...)
	p.Redaction.Allow = append([]string(nil), p.Redaction.Allow...)
	return p
}

// Validate checks one normalized or raw policy; the same rules apply to the
// YAML and the console.
func (p ContentCapturePolicy) Validate() error {
	if err := p.Redaction.Validate(); err != nil {
		return err
	}
	if p.SampleRate != nil && !(*p.SampleRate > 0 && *p.SampleRate <= 1) {
		return errors.New("content_capture.policies[].sample_rate must be in (0, 1]; use disabled to capture nothing")
	}
	// Checked as written: Normalized puts the purposes in a fixed order and
	// would hide a repetition.
	for i, v := range p.Purposes {
		for _, w := range p.Purposes[:i] {
			if v == w {
				return errors.New("content_capture.policies[].purposes lists audit, evaluation or both, once each")
			}
		}
	}
	p = p.Normalized()
	if !teamID.MatchString(p.Team) {
		return errors.New("content_capture.policies[].team must be a team ID")
	}
	switch p.Capture {
	case "request", "response", "both":
	default:
		return errors.New("content_capture.policies[].capture must be request, response or both")
	}
	if p.RetentionDays < 1 || p.RetentionDays > ContentCaptureMaxRetentionDays {
		return fmt.Errorf("content_capture.policies[].retention_days must be 1 to %d", ContentCaptureMaxRetentionDays)
	}
	if p.MaxBytes < ContentCaptureMinMaxBytes || p.MaxBytes > ContentCaptureMaxMaxBytes {
		return fmt.Errorf("content_capture.policies[].max_bytes must be %d to %d", ContentCaptureMinMaxBytes, ContentCaptureMaxMaxBytes)
	}
	switch p.Identifiers {
	case "", ContentIdentifiersPlain, ContentIdentifiersHashed:
	default:
		return errors.New("content_capture.policies[].identifiers must be plain or hashed")
	}
	switch p.RequestView {
	case ContentViewReceived, ContentViewSent, ContentViewBoth:
	default:
		return errors.New("content_capture.policies[].request_view must be received, sent or both")
	}
	if len(p.Purposes) > 3 {
		return errors.New("content_capture.policies[].purposes lists audit, evaluation or app_spans, once each")
	}
	seenPurpose := map[string]bool{}
	for _, v := range p.Purposes {
		if v != ContentPurposeAudit && v != ContentPurposeEvaluation && v != ContentPurposeAppSpans || seenPurpose[v] {
			return errors.New("content_capture.policies[].purposes lists audit, evaluation or app_spans, once each")
		}
		seenPurpose[v] = true
	}
	// A judge reads the masked request and the answer: a policy that keeps
	// neither cannot serve evaluation, and saying so here is better than a
	// rule that skips every request.
	if p.HasPurpose(ContentPurposeEvaluation) && (p.Capture != "both" || p.RequestView == ContentViewReceived) {
		return errors.New("content_capture.policies[] with the evaluation purpose needs capture both and request_view sent or both")
	}
	if len(p.Operations) > len(ContentCaptureOperations) {
		return errors.New("content_capture.policies[].operations lists chat, messages, responses or generate_content, once each")
	}
	seenOperation := map[string]bool{}
	for _, v := range p.Operations {
		known := false
		for _, op := range ContentCaptureOperations {
			known = known || op == v
		}
		if !known || seenOperation[v] {
			return errors.New("content_capture.policies[].operations lists chat, messages, responses or generate_content, once each")
		}
		seenOperation[v] = true
	}
	// The evaluation limits only ever narrow the policy.
	if l := p.Evaluation; !l.IsZero() {
		if !p.HasPurpose(ContentPurposeEvaluation) {
			return errors.New("content_capture.policies[].evaluation limits need the evaluation purpose")
		}
		if l.SampleRate != nil && !(*l.SampleRate > 0 && *l.SampleRate <= 1) {
			return errors.New("content_capture.policies[].evaluation.sample_rate must be in (0, 1]")
		}
		if l.RetentionDays < 0 || l.RetentionDays > p.RetentionDays {
			return errors.New("content_capture.policies[].evaluation.retention_days must be 1 to the policy's retention_days")
		}
		seen := map[string]bool{}
		for _, v := range l.Operations {
			if !p.Covers(v) || seen[v] {
				return errors.New("content_capture.policies[].evaluation.operations lists operations the policy captures, once each")
			}
			seen[v] = true
		}
		if len(l.Models) > contentCaptureMaxFilters {
			return fmt.Errorf("content_capture.policies[].evaluation.models allows at most %d models", contentCaptureMaxFilters)
		}
		seen = map[string]bool{}
		for _, v := range l.Models {
			if !contentCaptureFilterValue.MatchString(v) || seen[v] || len(p.Models) > 0 && !containsFilter(p.Models, v) {
				return errors.New("content_capture.policies[].evaluation.models lists distinct models the policy captures")
			}
			seen[v] = true
		}
	}
	if m := p.Media; !m.IsZero() {
		if m.MaxItems < 0 || m.MaxItems > ContentMediaMaxMaxItems {
			return fmt.Errorf("content_capture.policies[].media.max_items must be 1 to %d", ContentMediaMaxMaxItems)
		}
		if m.MaxItemBytes != 0 && (m.MaxItemBytes < ContentMediaMinMaxItemBytes || m.MaxItemBytes > ContentMediaMaxMaxItemBytes) {
			return fmt.Errorf("content_capture.policies[].media.max_item_bytes must be %d to %d", ContentMediaMinMaxItemBytes, ContentMediaMaxMaxItemBytes)
		}
		if m.MaxTeamBytes != 0 && (m.MaxTeamBytes < ContentMediaMinMaxTeamBytes || m.MaxTeamBytes > ContentMediaMaxMaxTeamBytes) {
			return fmt.Errorf("content_capture.policies[].media.max_team_bytes must be %d to %d", ContentMediaMinMaxTeamBytes, int64(ContentMediaMaxMaxTeamBytes))
		}
	}
	for _, list := range [][]string{p.Keys, p.Models} {
		if len(list) > contentCaptureMaxFilters {
			return fmt.Errorf("content_capture.policies[] allows at most %d keys and %d models", contentCaptureMaxFilters, contentCaptureMaxFilters)
		}
		seen := map[string]bool{}
		for _, v := range list {
			if !contentCaptureFilterValue.MatchString(v) || seen[v] {
				return errors.New("content_capture.policies[] keys and models must be distinct identifiers")
			}
			seen[v] = true
		}
	}
	return nil
}

// Rate is the sampling rate of a normalized policy.
func (p ContentCapturePolicy) Rate() float64 {
	if p.SampleRate == nil {
		return 1
	}
	return *p.SampleRate
}

// Clone deep-copies the YAML base.
func (c ContentCaptureConfig) Clone() ContentCaptureConfig {
	out := ContentCaptureConfig{}
	for _, p := range c.Policies {
		if p.SampleRate != nil {
			rate := *p.SampleRate
			p.SampleRate = &rate
		}
		p.Keys = append([]string(nil), p.Keys...)
		p.Models = append([]string(nil), p.Models...)
		p.Purposes = append([]string(nil), p.Purposes...)
		p.Operations = append([]string(nil), p.Operations...)
		if p.Evaluation.SampleRate != nil {
			rate := *p.Evaluation.SampleRate
			p.Evaluation.SampleRate = &rate
		}
		p.Evaluation.Models = append([]string(nil), p.Evaluation.Models...)
		p.Evaluation.Operations = append([]string(nil), p.Evaluation.Operations...)
		p.Redaction.Entities = append([]string(nil), p.Redaction.Entities...)
		p.Redaction.Allow = append([]string(nil), p.Redaction.Allow...)
		out.Policies = append(out.Policies, p)
	}
	out.Redaction = c.Redaction
	return out
}

// ValidateContentCapture checks the YAML policies and, with the flag on,
// that the content key is present and usable: a capture that cannot be
// encrypted is refused at boot rather than dropped on every request.
func (c *Config) ValidateContentCapture() error {
	seen := map[string]bool{}
	for _, p := range c.ContentCapture.Policies {
		if err := p.Validate(); err != nil {
			return err
		}
		if seen[p.Team] {
			return errors.New("content_capture.policies[] has one entry per team")
		}
		seen[p.Team] = true
	}
	s := c.Storage
	for _, name := range []string{s.ContentEncryptionKeyEnv, s.ContentEncryptionPreviousKeyEnv} {
		if name != "" && !storageEnvName.MatchString(name) {
			return errors.New("storage content encryption key references must be environment variable names")
		}
	}
	// content_key_rotation checks stored records against the
	// configured keys at boot and rewraps them; it needs both a database and
	// a current key even when new capture is switched off.
	if c.Features["content_key_rotation"] {
		if s.ContentEncryptionKeyEnv == "" {
			return errors.New("content_key_rotation requires storage.content_encryption_key_env")
		}
		if Secret(s.DatabaseURLEnv) == "" {
			return s.DatabaseRequired()
		}
		keys, err := ContentEncryptionKeys(s)
		if err != nil {
			return err
		}
		if len(keys) == 0 {
			return errors.New("content_key_rotation requires storage.content_encryption_key_env with a 32-byte hex key")
		}
	}
	if c.Features["content_capture_evaluation"] && !c.Features["content_capture"] {
		return errors.New("content_capture_evaluation requires content_capture")
	}
	if err := c.ContentCapture.Redaction.Validate(); err != nil {
		return err
	}
	if c.Features["stored_content_redaction"] && c.ContentCapture.Redaction.URL == "" {
		for _, p := range c.ContentCapture.Policies {
			if p.Redaction.Level == ContentRedactionStrict {
				return errors.New("content_capture.policies[].redaction.level strict needs content_capture.redaction.url")
			}
		}
	}
	for _, flag := range []string{"content_capture_media", "content_capture_reasoning", "stored_content_redaction"} {
		if c.Features[flag] && !c.Features["content_capture"] {
			return errors.New(flag + " requires content_capture")
		}
	}
	if !c.Features["content_capture"] {
		return nil
	}
	if !c.Features["console_users"] {
		return errors.New("content_capture requires console_users: every read is attributed to a named user")
	}
	if Secret(s.DatabaseURLEnv) == "" {
		return s.DatabaseRequired()
	}
	keys, err := ContentEncryptionKeys(s)
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return errors.New("content_capture requires storage.content_encryption_key_env with a 32-byte hex key")
	}
	return nil
}

// ContentKey is one key-encryption key for captured content. Ref is a
// stable, non-reversible identifier stored beside each record, so a read
// picks the key that wrapped it.
type ContentKey struct {
	Ref string
	Key []byte
}

// ContentEncryptionKeys resolves the current key first, then the previous
// one (accepted for reads only, during a rotation). A configured name that
// resolves to nothing or to a malformed value is an error: a silent fallback
// would write with the wrong key or none.
func ContentEncryptionKeys(s Storage) ([]ContentKey, error) {
	var out []ContentKey
	for i, name := range []string{s.ContentEncryptionKeyEnv, s.ContentEncryptionPreviousKeyEnv} {
		if name == "" {
			if i == 0 && s.ContentEncryptionPreviousKeyEnv != "" {
				return nil, errors.New("storage.content_encryption_previous_key_env requires storage.content_encryption_key_env")
			}
			continue
		}
		raw := strings.TrimSpace(Secret(name))
		if raw == "" {
			if i == 0 {
				return nil, nil
			}
			return nil, errors.New("storage.content_encryption_previous_key_env names a variable that is not set")
		}
		key, err := hex.DecodeString(raw)
		if err != nil || len(key) != 32 {
			return nil, errors.New("content encryption keys must be 32 bytes in hex")
		}
		out = append(out, ContentKey{Ref: contentKeyRef(key), Key: key})
	}
	if len(out) == 2 && out[0].Ref == out[1].Ref {
		return nil, errors.New("storage.content_encryption_previous_key_env must differ from the current key")
	}
	return out, nil
}

// contentKeyRef identifies a key without revealing it: an HMAC under the key
// itself with a fixed label, cut to 16 hex characters.
func contentKeyRef(key []byte) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("gateway-content-capture-key-ref:v1"))
	return hex.EncodeToString(m.Sum(nil))[:16]
}
