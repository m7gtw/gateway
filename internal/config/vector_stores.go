package config

import (
	"fmt"

	"github.com/m7gtw/gateway/internal/lazyregexp"
)

// VectorStoresConfig bounds team vector stores. Limits are the
// quota: every store is checked against them inside the ingest transaction.
type VectorStoresConfig struct {
	metadata         domainOrigins
	MaxStoresPerTeam int   `yaml:"max_stores_per_team"`
	MaxDocuments     int   `yaml:"max_documents"`
	MaxBytes         int64 `yaml:"max_bytes"`
	MaxChunks        int   `yaml:"max_chunks"`
	ChunkChars       int   `yaml:"chunk_chars"`
	ChunkOverlap     int   `yaml:"chunk_overlap"`
	// OCRModel is the alias that turns PDF and image files into text
	// before indexing; empty refuses those files.
	OCRModel string                `yaml:"ocr_model,omitempty"`
	Stores   []DeclaredVectorStore `yaml:"stores"`
}

// DeclaredVectorStore is owned by YAML: the API and console can read it and
// ingest into it, but never rename, reshare or delete it.
type DeclaredVectorStore struct {
	ID             string   `yaml:"id"`
	Name           string   `yaml:"name"`
	Team           string   `yaml:"team"`
	EmbeddingModel string   `yaml:"embedding_model"`
	SharedWith     []string `yaml:"shared_with"`
}

// Declared IDs use a hyphen, so they never collide with generated vs_<hex>.
var declaredVectorStoreID = lazyregexp.New(`^vs-[a-z0-9-]{1,60}$`)

// VectorStoreLimits returns the effective limits with defaults applied.
func (c *Config) VectorStoreLimits() VectorStoresConfig {
	return normalizedVectorPolicy(c.VectorStores)
}

func (c *Config) ValidateVectorStores() error {
	v := c.VectorStores
	if !c.Features["vector_stores"] {
		if len(v.Stores) > 0 {
			return fmt.Errorf("vector_stores.stores requires the vector_stores feature")
		}
		return nil
	}
	if !c.Features["embeddings"] {
		return fmt.Errorf("vector_stores requires embeddings")
	}
	// The search scans every chunk of one store in the database, so the chunk
	// ceiling is what keeps a search bounded.
	switch {
	case !validApplicationInteger(vectorStoresPolicy, applicationInteger(vectorStoresPolicy, int64(v.MaxStoresPerTeam))):
		return fmt.Errorf("vector_stores.max_stores_per_team must be 1-1000")
	case !validApplicationInteger(vectorDocumentsPolicy, applicationInteger(vectorDocumentsPolicy, int64(v.MaxDocuments))):
		return fmt.Errorf("vector_stores.max_documents must be 1-100000")
	case !validApplicationInteger(vectorBytesPolicy, applicationInteger(vectorBytesPolicy, v.MaxBytes)):
		return fmt.Errorf("vector_stores.max_bytes must be at most 1 GiB")
	case !validApplicationInteger(vectorChunksPolicy, applicationInteger(vectorChunksPolicy, int64(v.MaxChunks))):
		return fmt.Errorf("vector_stores.max_chunks must be 1-50000")
	case !validApplicationInteger(vectorCharactersPolicy, applicationInteger(vectorCharactersPolicy, int64(v.ChunkChars))):
		return fmt.Errorf("vector_stores.chunk_chars must be 200-8000")
	}
	if v.OCRModel != "" {
		m, ok := c.resolveDeclaredModel(v.OCRModel)
		if !ok || IsWildcardAlias(v.OCRModel) || !m.Supports("ocr") || !c.Features["ocr"] {
			return fmt.Errorf("vector_stores.ocr_model must be an alias with the ocr capability, and the ocr feature must be on")
		}
	}
	limits := c.VectorStoreLimits()
	if v.ChunkOverlap < 0 || limits.ChunkOverlap >= limits.ChunkChars/2 {
		return fmt.Errorf("vector_stores.chunk_overlap must be below half of chunk_chars")
	}
	seen := map[string]bool{}
	for _, s := range v.Stores {
		if !declaredVectorStoreID.MatchString(s.ID) || seen[s.ID] {
			return fmt.Errorf("vector store %q: id must match vs-<name> and be unique", s.ID)
		}
		seen[s.ID] = true
		if !ValidOrganizationName(s.Name) {
			return fmt.Errorf("vector store %q: name must be 1-80 characters", s.ID)
		}
		if !teamID.MatchString(s.Team) {
			return fmt.Errorf("vector store %q: invalid team", s.ID)
		}
		if !c.EmbeddingModel(s.EmbeddingModel) {
			return fmt.Errorf("vector store %q: embedding_model must be an enabled alias that supports embeddings", s.ID)
		}
		shared := map[string]bool{}
		for _, t := range s.SharedWith {
			if !teamID.MatchString(t) || t == s.Team || shared[t] || len(s.SharedWith) > 64 {
				return fmt.Errorf("vector store %q: invalid or duplicate shared team %q", s.ID, t)
			}
			shared[t] = true
		}
	}
	return nil
}

// EmbeddingModel reports whether alias is an enabled model that embeds.
func (c *Config) EmbeddingModel(alias string) bool {
	for i := range c.Models {
		if c.Models[i].ID == alias {
			return !c.Models[i].Disabled && c.Models[i].Supports("embeddings")
		}
	}
	return false
}
