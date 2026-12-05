package config

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MCPToolSearchConfig bounds authorized tool search. It is boot
// configuration under mcp_execution: the API and console show the effective
// values read-only. Zero values take the documented defaults.
type MCPToolSearchConfig struct {
	// Mode is lexical (the default, no provider call) or embedding.
	Mode string `yaml:"mode" json:"mode"`
	// EmbeddingModel is the embeddings alias the caller's own key must be
	// allowed to use; required by embedding mode.
	EmbeddingModel string `yaml:"embedding_model" json:"embedding_model"`
	// MaxResults is both the default and the ceiling of one search.
	MaxResults int `yaml:"max_results" json:"max_results"`
	// MaxQueryChars bounds the query in Unicode characters.
	MaxQueryChars int `yaml:"max_query_chars" json:"max_query_chars"`
	// MaxEmbeddingInputs bounds the texts one search may send for
	// embedding (cache misses plus the query); the rest is reported as
	// not embedded instead of being sent.
	MaxEmbeddingInputs int `yaml:"max_embedding_inputs" json:"max_embedding_inputs"`
	// CacheEntries bounds the process-local vector cache; 0 disables it.
	CacheEntries *int `yaml:"cache_entries" json:"cache_entries"`
}

const (
	MCPToolSearchLexical   = "lexical"
	MCPToolSearchEmbedding = "embedding"
)

// Effective returns the configuration with its defaults applied.
func (t MCPToolSearchConfig) Effective() MCPToolSearchConfig {
	if t.Mode == "" {
		t.Mode = MCPToolSearchLexical
	}
	if t.MaxResults == 0 {
		t.MaxResults = 10
	}
	if t.MaxQueryChars == 0 {
		t.MaxQueryChars = 512
	}
	if t.MaxEmbeddingInputs == 0 {
		t.MaxEmbeddingInputs = 128
	}
	if t.CacheEntries == nil {
		entries := 4096
		t.CacheEntries = &entries
	} else {
		entries := *t.CacheEntries
		t.CacheEntries = &entries
	}
	return t
}

func (t MCPToolSearchConfig) validate() error {
	e := t.Effective()
	switch e.Mode {
	case MCPToolSearchLexical:
		if t.EmbeddingModel != "" {
			return fmt.Errorf("mcp_execution.tool_search.embedding_model applies only to mode embedding")
		}
	case MCPToolSearchEmbedding:
		if !ValidModelAliasID(e.EmbeddingModel) {
			return fmt.Errorf("mcp_execution.tool_search.embedding_model must name an embeddings alias in mode embedding")
		}
	default:
		return fmt.Errorf("mcp_execution.tool_search.mode must be lexical or embedding")
	}
	switch {
	case e.MaxResults < 1 || e.MaxResults > 50:
		return fmt.Errorf("mcp_execution.tool_search.max_results must be 1-50")
	case e.MaxQueryChars < 16 || e.MaxQueryChars > 4096:
		return fmt.Errorf("mcp_execution.tool_search.max_query_chars must be 16-4096")
	case e.MaxEmbeddingInputs < 1 || e.MaxEmbeddingInputs > 1024:
		return fmt.Errorf("mcp_execution.tool_search.max_embedding_inputs must be 1-1024")
	case *e.CacheEntries < 0 || *e.CacheEntries > 65536:
		return fmt.Errorf("mcp_execution.tool_search.cache_entries must be 0-65536")
	}
	return nil
}

// ValidModelAliasID is a bounded single-line alias reference; whether it
// resolves is checked against the live models at search time.
func ValidModelAliasID(id string) bool {
	return id != "" && len(id) <= 256 && strings.TrimSpace(id) == id && !strings.ContainsAny(id, "\r\n\x00")
}

// ValidMCPToolDescription bounds operator-written tool descriptions used for
// search: at most 300 characters, printable, single line.
func ValidMCPToolDescription(s string) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > 300 || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}
