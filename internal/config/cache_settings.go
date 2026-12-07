package config

import (
	"errors"
	"strconv"

	"go.yaml.in/yaml/v3"
)

type cacheOrigins struct {
	known    bool
	explicit [5]bool
}

type CacheSetting struct {
	BootSetting
	Applicable bool `json:"applicable"`
}

type CachePolicySummary struct {
	Backend  *string        `json:"backend"`
	Settings []CacheSetting `json:"settings"`
}

func markCacheOrigins(doc *yaml.Node, c *Config) error {
	var selected struct {
		Cache struct {
			Timeout     string `yaml:"timeout"`
			Entries     *int   `yaml:"max_entries"`
			Bytes       *int   `yaml:"max_bytes"`
			Response    *int   `yaml:"max_response_bytes"`
			Concurrency *int   `yaml:"max_concurrency"`
		} `yaml:"cache_backend"`
	}
	if err := doc.Decode(&selected); err != nil {
		return errors.New("cache configuration provenance is unavailable")
	}
	b := selected.Cache
	c.CacheBackend.origins = cacheOrigins{known: true, explicit: [5]bool{b.Timeout != "", b.Entries != nil, b.Bytes != nil, b.Response != nil, b.Concurrency != nil}}
	return nil
}

// PolicySummary exposes only five bounded scalar policies. Installed memory
// does not consume timeout/concurrency, so those values stay unavailable there.
// This method never reads ENV, secrets, endpoints or service health.
func (b CacheBackendConfig) PolicySummary(installed bool) CachePolicySummary {
	keys := [5]string{"timeout", "max_entries", "max_bytes", "max_response_bytes", "max_concurrency"}
	defaults := [5]string{cacheDurations[cacheTimeoutPolicy].fallback, strconv.Itoa(cacheIntegers[cacheEntriesPolicy].fallback), strconv.Itoa(cacheIntegers[cacheBytesPolicy].fallback), strconv.Itoa(cacheIntegers[cacheResponsePolicy].fallback), strconv.Itoa(cacheIntegers[cacheConcurrencyPolicy].fallback)}
	kind := b.Kind()
	knownKind := validCacheEnum(cacheBackendPolicy, kind)
	out := CachePolicySummary{Settings: make([]CacheSetting, 5)}
	if knownKind {
		out.Backend = &kind
	}
	values := [5]string{b.Duration().String(), strconv.Itoa(b.EntryLimit()), strconv.Itoa(b.ByteLimit()), strconv.Itoa(b.BodyLimit()), strconv.Itoa(b.ConcurrencyLimit())}
	valid := [5]bool{validCacheDuration(cacheTimeoutPolicy, b.Duration()), validCacheInteger(cacheEntriesPolicy, b.EntryLimit()), validCacheInteger(cacheBytesPolicy, b.ByteLimit()), validCacheInteger(cacheResponsePolicy, b.BodyLimit()), validCacheInteger(cacheConcurrencyPolicy, b.ConcurrencyLimit())}
	for i, key := range keys {
		applicable := knownKind && (kind != "memory" || i != 0 && i != 4)
		row := CacheSetting{BootSetting: BootSetting{Key: "cache_backend." + key, Group: "cache", Default: defaults[i], RestartRequired: true}, Applicable: applicable}
		source, known := "default", b.origins.known && (b.Source == "" || b.Source == "yaml")
		if b.origins.explicit[i] {
			source = "yaml"
		}
		if b.Source == "console" {
			source, known = "console", true
			if knownKind && valid[i] {
				row.RestartRequired = false
			}
		}
		if knownKind && known && valid[i] && (!installed || applicable) {
			value := values[i]
			row.Value, row.Source = &value, &source
		}
		out.Settings[i] = row
	}
	return out
}
