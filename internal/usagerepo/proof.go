package usagerepo

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// EventFingerprint hashes original DTO spelling, before any SQL projection.
// Transient event fields retain their established JSON tags.
func EventFingerprint(e UsageEvent, v *UsageValuation) (string, error) {
	// The origin classifies the request; it is not proof of usage.
	e.Origin, e.HelperKind, e.ParentRequestID, e.BatchID = "", "", "", ""
	// The prompt revision describes how the request was built.
	e.PromptID, e.PromptRevision, e.PromptSource, e.PromptLabel = "", 0, "", ""
	// The client is a label the caller asserts, not proof of usage.
	e.Client = ""
	raw, err := json.Marshal(struct {
		Event     UsageEvent
		Valuation *UsageValuation
	}{e, v})
	if err != nil {
		return "", err
	}
	fp := sha256.Sum256(raw)
	return hex.EncodeToString(fp[:]), nil
}
func FinalFingerprint(e UsageEvent, v *UsageValuation, uncertain bool) (string, error) {
	// The organization follows from the team; leaving it out keeps
	// fingerprints of events finalized before it was recorded stable.
	e.Organization = ""
	// The feedback key is caller metadata for joins, not proof of usage.
	e.FeedbackKey = ""
	e.Origin, e.HelperKind, e.ParentRequestID, e.BatchID = "", "", "", ""
	e.PromptID, e.PromptRevision, e.PromptSource, e.PromptLabel = "", 0, "", ""
	// The client is a label the caller asserts, not proof of usage.
	e.Client = ""
	raw, err := json.Marshal(struct {
		Event     UsageEvent
		Valuation *UsageValuation
		Uncertain bool
	}{e, v, uncertain})
	if err != nil {
		return "", err
	}
	fp := sha256.Sum256(raw)
	return hex.EncodeToString(fp[:]), nil
}
