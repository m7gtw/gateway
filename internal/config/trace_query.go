package config

import "fmt"

// TraceQueryConfig is the YAML block `trace_query`: the bounds
// of the query language's text search and of saved views. Unset numbers
// take their defaults; the block is read at startup.
type TraceQueryConfig struct {
	// TextSearchMaxRecords bounds the captured records one text search
	// reads, newest first. A pointer so that an explicit 0 (text search
	// off) is not read as "omitted".
	TextSearchMaxRecords *int `yaml:"text_search_max_records" json:"text_search_max_records,omitempty"`
	// TextSearchMaxRecordBytes bounds the text read of one record (its
	// sent view and its answer, each).
	TextSearchMaxRecordBytes int `yaml:"text_search_max_record_bytes" json:"text_search_max_record_bytes,omitempty"`
	// SavedViewsPerOwner and SavedViewsTotal bound the saved views.
	SavedViewsPerOwner int `yaml:"saved_views_per_owner" json:"saved_views_per_owner,omitempty"`
	SavedViewsTotal    int `yaml:"saved_views_total" json:"saved_views_total,omitempty"`
}

// Defaults and bounds of the trace_query block.
const (
	TraceQueryDefaultTextSearchRecords     = 500
	TraceQueryMaxTextSearchRecords         = 5000
	TraceQueryDefaultTextSearchRecordBytes = 64 << 10
	TraceQueryMinTextSearchRecordBytes     = 1 << 10
	TraceQueryMaxTextSearchRecordBytes     = 1 << 20
	TraceQueryDefaultSavedViewsPerOwner    = 50
	TraceQueryMaxSavedViewsPerOwner        = 500
	TraceQueryDefaultSavedViewsTotal       = 10000
	TraceQueryMaxSavedViewsTotal           = 100000
)

// TextSearchRecords is the effective record bound; 0 turns text search off.
func (c TraceQueryConfig) TextSearchRecords() int {
	if c.TextSearchMaxRecords == nil {
		return TraceQueryDefaultTextSearchRecords
	}
	return *c.TextSearchMaxRecords
}

// TextSearchRecordBytes is the effective per-record text bound.
func (c TraceQueryConfig) TextSearchRecordBytes() int {
	if c.TextSearchMaxRecordBytes == 0 {
		return TraceQueryDefaultTextSearchRecordBytes
	}
	return c.TextSearchMaxRecordBytes
}

// ViewsPerOwner is the effective number of saved views one person keeps.
func (c TraceQueryConfig) ViewsPerOwner() int {
	if c.SavedViewsPerOwner == 0 {
		return TraceQueryDefaultSavedViewsPerOwner
	}
	return c.SavedViewsPerOwner
}

// ViewsTotal is the effective number of saved views the gateway keeps.
func (c TraceQueryConfig) ViewsTotal() int {
	if c.SavedViewsTotal == 0 {
		return TraceQueryDefaultSavedViewsTotal
	}
	return c.SavedViewsTotal
}

// Validate refuses a value outside its bounds.
func (c TraceQueryConfig) Validate() error {
	if n := c.TextSearchMaxRecords; n != nil && (*n < 0 || *n > TraceQueryMaxTextSearchRecords) {
		return fmt.Errorf("trace_query.text_search_max_records must be 0 to %d", TraceQueryMaxTextSearchRecords)
	}
	if n := c.TextSearchMaxRecordBytes; n != 0 && (n < TraceQueryMinTextSearchRecordBytes || n > TraceQueryMaxTextSearchRecordBytes) {
		return fmt.Errorf("trace_query.text_search_max_record_bytes must be %d to %d", TraceQueryMinTextSearchRecordBytes, TraceQueryMaxTextSearchRecordBytes)
	}
	if n := c.SavedViewsPerOwner; n != 0 && (n < 1 || n > TraceQueryMaxSavedViewsPerOwner) {
		return fmt.Errorf("trace_query.saved_views_per_owner must be 1 to %d", TraceQueryMaxSavedViewsPerOwner)
	}
	if n := c.SavedViewsTotal; n != 0 && (n < 1 || n > TraceQueryMaxSavedViewsTotal) {
		return fmt.Errorf("trace_query.saved_views_total must be 1 to %d", TraceQueryMaxSavedViewsTotal)
	}
	if c.ViewsPerOwner() > c.ViewsTotal() {
		return fmt.Errorf("trace_query.saved_views_per_owner must not exceed saved_views_total")
	}
	return nil
}
