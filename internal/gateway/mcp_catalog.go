package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/m7gtw/gateway/internal/corekit"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MCP server catalog. Rather than a fixed list of servers, this
// reads the official MCP Registry live, so the catalog is as current as
// the registry. Each answer is cached for ten minutes per query. Only the
// latest version of each server is listed; remote servers (streamable HTTP
// or SSE) can be connected as they are, package-only ones run locally and
// are marked so.

var mcpRegistryURL = "https://registry.modelcontextprotocol.io/v0/servers"

const (
	mcpCatalogTTL      = 10 * time.Minute
	mcpCatalogMaxBytes = 4 << 20
)

type mcpCatalogHeader struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required"`
	Secret      bool   `json:"secret"`
}

type mcpCatalogRemote struct {
	Transport string             `json:"transport"`
	URL       string             `json:"url"`
	Headers   []mcpCatalogHeader `json:"headers"`
}

type mcpCatalogEntry struct {
	Name        string             `json:"name"`
	Title       string             `json:"title"`
	Description string             `json:"description"`
	Version     string             `json:"version"`
	Repository  string             `json:"repository,omitempty"`
	UpdatedAt   string             `json:"updated_at,omitempty"`
	Remotes     []mcpCatalogRemote `json:"remotes"`
	Packages    []string           `json:"packages"`
	LocalOnly   bool               `json:"local_only"`
}

type mcpCatalogPage struct {
	Source     string            `json:"source"`
	Servers    []mcpCatalogEntry `json:"servers"`
	NextCursor string            `json:"next_cursor,omitempty"`
	FetchedAt  time.Time         `json:"fetched_at"`
}

type mcpCatalogCache struct {
	mu    sync.Mutex
	pages map[string]mcpCatalogPage
}

var mcpCatalogs = &mcpCatalogCache{pages: map[string]mcpCatalogPage{}}

func (s *Server) mcpCatalog(w http.ResponseWriter, r *http.Request) {
	if !s.requireSession(w, r, false) {
		return
	}
	if !s.current(r).Features["mcp_catalog"] {
		problem(w, 404, "feature_disabled", "MCP catalog is disabled")
		return
	}
	q := r.URL.Query()
	search := strings.TrimSpace(q.Get("search"))
	cursor := q.Get("cursor")
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	if len(search) > 100 || len(cursor) > 300 {
		problem(w, 400, "invalid_request", "search is up to 100 characters")
		return
	}
	key := search + "\x00" + cursor + "\x00" + strconv.Itoa(limit)
	mcpCatalogs.mu.Lock()
	page, ok := mcpCatalogs.pages[key]
	mcpCatalogs.mu.Unlock()
	if !ok || time.Since(page.FetchedAt) > mcpCatalogTTL {
		// timeout-policy:outbound the public MCP Registry answers one catalog page; a stale cached page is served when it does not
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		fresh, err := s.fetchMCPCatalog(ctx, search, cursor, limit)
		if err != nil {
			if !ok {
				s.failAs(w, r, "mcp_catalog_unavailable", 503, "catalog_unavailable", "The MCP Registry is unavailable", errors.New(upstreamCause(err)))
				return
			}
			// A stale page beats none; say so.
			w.Header().Set("Warning", `110 - "stale MCP catalog"`)
		} else {
			page = fresh
			mcpCatalogs.mu.Lock()
			if len(mcpCatalogs.pages) > 500 {
				mcpCatalogs.pages = map[string]mcpCatalogPage{}
			}
			mcpCatalogs.pages[key] = page
			mcpCatalogs.mu.Unlock()
		}
	}
	corekit.WriteJSON(w, 200, page)
}

func (s *Server) fetchMCPCatalog(ctx context.Context, search, cursor string, limit int) (mcpCatalogPage, error) {
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if search != "" {
		q.Set("search", search)
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", mcpRegistryURL+"?"+q.Encode(), nil)
	if err != nil {
		return mcpCatalogPage{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.catalogClient.Do(req)
	if err != nil {
		return mcpCatalogPage{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return mcpCatalogPage{}, errors.New("registry status " + strconv.Itoa(resp.StatusCode))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, mcpCatalogMaxBytes+1))
	if err != nil || len(raw) > mcpCatalogMaxBytes {
		return mcpCatalogPage{}, errors.New("registry answer too large or unreadable")
	}
	var doc struct {
		Servers []struct {
			Server struct {
				Name        string `json:"name"`
				Title       string `json:"title"`
				Description string `json:"description"`
				Version     string `json:"version"`
				Repository  struct {
					URL string `json:"url"`
				} `json:"repository"`
				Remotes []struct {
					Type    string `json:"type"`
					URL     string `json:"url"`
					Headers []struct {
						Name        string `json:"name"`
						Description string `json:"description"`
						IsRequired  bool   `json:"isRequired"`
						IsSecret    bool   `json:"isSecret"`
					} `json:"headers"`
				} `json:"remotes"`
				Packages []struct {
					RegistryType string `json:"registryType"`
					Identifier   string `json:"identifier"`
				} `json:"packages"`
			} `json:"server"`
			Meta struct {
				Official struct {
					Status    string `json:"status"`
					UpdatedAt string `json:"updatedAt"`
					IsLatest  bool   `json:"isLatest"`
				} `json:"io.modelcontextprotocol.registry/official"`
			} `json:"_meta"`
		} `json:"servers"`
		Metadata struct {
			NextCursor string `json:"nextCursor"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return mcpCatalogPage{}, errors.New("registry answer is not the v0 format")
	}
	page := mcpCatalogPage{Source: "registry.modelcontextprotocol.io", Servers: []mcpCatalogEntry{}, NextCursor: doc.Metadata.NextCursor, FetchedAt: time.Now().UTC()}
	for _, item := range doc.Servers {
		sv, meta := item.Server, item.Meta.Official
		if !meta.IsLatest || (meta.Status != "" && meta.Status != "active") || sv.Name == "" {
			continue
		}
		entry := mcpCatalogEntry{Name: sv.Name, Title: sv.Title, Description: sv.Description, Version: sv.Version, Repository: sv.Repository.URL, UpdatedAt: meta.UpdatedAt, Remotes: []mcpCatalogRemote{}, Packages: []string{}}
		if entry.Title == "" {
			entry.Title = sv.Name[strings.LastIndex(sv.Name, "/")+1:]
		}
		for _, rm := range sv.Remotes {
			transport := map[string]string{"streamable-http": "streamable_http", "sse": "sse"}[rm.Type]
			u, err := url.Parse(rm.URL)
			if transport == "" || err != nil || u.Scheme != "https" || u.Host == "" {
				// Only HTTPS remotes the gateway can connect are offered.
				continue
			}
			remote := mcpCatalogRemote{Transport: transport, URL: rm.URL, Headers: []mcpCatalogHeader{}}
			for _, h := range rm.Headers {
				remote.Headers = append(remote.Headers, mcpCatalogHeader{Name: h.Name, Description: h.Description, Required: h.IsRequired, Secret: h.IsSecret})
			}
			entry.Remotes = append(entry.Remotes, remote)
		}
		for _, p := range sv.Packages {
			if p.Identifier != "" {
				entry.Packages = append(entry.Packages, p.RegistryType+":"+p.Identifier)
			}
		}
		entry.LocalOnly = len(entry.Remotes) == 0
		page.Servers = append(page.Servers, entry)
	}
	return page, nil
}
