package store

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// The agents page (agent_insights): what the gateway knows of
// the agents that use it, from the request spans that name an agent (the
// client's X-Gateway-Agent-Id, or the agent a recognized run
// named). A version is the client's X-Gateway-Agent-Version when it
// sends one, else a fingerprint of the request's instructions, tools and
// model: the request span carries the version and the hashes, and the
// catalogue gateway_agent_versions keeps per version what a comparison
// shows (models, tool names, the hashes, a recent request to read the
// instructions from for a reader of captured content). Figures are read
// from the spans of the engine in use; the catalogue lives in the database
// on both engines (a few rows per agent and version, no content).

// AgentVersionFacts are what a request span tells of its agent's version.
type AgentVersionFacts struct {
	Version, Declared                  string
	Model, InstructionsHash, ToolsHash string
	Tools                              []string
}

// migrateAgentVersions (283) creates the version catalogue.
func migrateAgentVersions(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=283)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_agent_versions(
 team_id TEXT NOT NULL CHECK(char_length(team_id) BETWEEN 1 AND 256),
 organization_id TEXT NOT NULL DEFAULT '' CHECK(char_length(organization_id)<=256),
 agent TEXT NOT NULL CHECK(char_length(agent) BETWEEN 1 AND 128),
 version TEXT NOT NULL CHECK(char_length(version) BETWEEN 1 AND 64),
 declared BOOLEAN NOT NULL DEFAULT false,
 models TEXT[] NOT NULL DEFAULT '{}' CHECK(cardinality(models)<=8),
 instructions_hashes TEXT[] NOT NULL DEFAULT '{}' CHECK(cardinality(instructions_hashes)<=8),
 tools_hashes TEXT[] NOT NULL DEFAULT '{}' CHECK(cardinality(tools_hashes)<=8),
 tools TEXT[] NOT NULL DEFAULT '{}' CHECK(cardinality(tools)<=64),
 sample_request_id TEXT NOT NULL DEFAULT '' CHECK(char_length(sample_request_id)<=128),
 first_at TIMESTAMPTZ NOT NULL,
 last_at TIMESTAMPTZ NOT NULL,
 requests BIGINT NOT NULL DEFAULT 0,
 PRIMARY KEY(team_id,agent,version,organization_id));
CREATE INDEX gateway_agent_versions_last_idx ON gateway_agent_versions(last_at);
INSERT INTO gateway_schema_migrations(version) VALUES(283)`)
	return e
}

// AgentVersionRow is one version of one agent in the catalogue.
type AgentVersionRow struct {
	TeamID             string    `json:"team_id"`
	OrganizationID     string    `json:"-"`
	Agent              string    `json:"agent"`
	Version            string    `json:"version"`
	Declared           bool      `json:"declared"`
	Models             []string  `json:"models"`
	InstructionsHashes []string  `json:"instructions_hashes"`
	ToolsHashes        []string  `json:"tools_hashes"`
	Tools              []string  `json:"tools,omitempty"`
	SampleRequestID    string    `json:"-"`
	FirstAt            time.Time `json:"first_at"`
	LastAt             time.Time `json:"last_at"`
	Requests           int64     `json:"requests"`
}

// UpsertAgentVersions records the versions a written batch of spans used.
func (s *Store) UpsertAgentVersions(ctx context.Context, rows []SpanRow) error {
	type key struct{ team, org, agent, version string }
	type acc struct {
		facts       AgentVersionFacts
		first, last time.Time
		request     string
		n           int64
	}
	by := map[key]*acc{}
	for _, r := range rows {
		if r.Kind != SpanKindRequest || r.AgentID == "" || r.AgentVersion == nil {
			continue
		}
		k := key{r.TeamID, r.OrganizationID, r.AgentID, r.AgentVersion.Version}
		a := by[k]
		if a == nil {
			a = &acc{facts: *r.AgentVersion, first: r.StartedAt, last: r.StartedAt}
			by[k] = a
		}
		if r.StartedAt.Before(a.first) {
			a.first = r.StartedAt
		}
		if !r.StartedAt.Before(a.last) {
			a.last, a.request = r.StartedAt, r.RequestID
		}
		a.n++
	}
	if len(by) == 0 {
		return nil
	}
	keys := make([]key, 0, len(by))
	for k := range by {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.team != b.team {
			return a.team < b.team
		}
		if a.agent != b.agent {
			return a.agent < b.agent
		}
		if a.version != b.version {
			return a.version < b.version
		}
		return a.org < b.org
	})
	b := &pgx.Batch{}
	for _, k := range keys {
		a := by[k]
		f := a.facts
		tools := f.Tools
		if tools == nil {
			// A request that offers no tools has none: the column is NOT NULL,
			// and one failed row would lose the whole batch.
			tools = []string{}
		}
		if len(tools) > 64 {
			tools = tools[:64]
		}
		b.Queue(`INSERT INTO gateway_agent_versions AS t(team_id,organization_id,agent,version,declared,models,instructions_hashes,tools_hashes,tools,sample_request_id,first_at,last_at,requests)
VALUES($1,$2,$3,$4,$5,CASE WHEN $6='' THEN '{}'::text[] ELSE ARRAY[$6] END,CASE WHEN $7='' THEN '{}'::text[] ELSE ARRAY[$7] END,CASE WHEN $8='' THEN '{}'::text[] ELSE ARRAY[$8] END,$9,$10,$11,$12,$13)
ON CONFLICT(team_id,agent,version,organization_id) DO UPDATE SET
 models=(SELECT coalesce(array_agg(DISTINCT m),'{}') FROM (SELECT unnest(t.models||EXCLUDED.models) AS m LIMIT 8) x),
 instructions_hashes=(SELECT coalesce(array_agg(DISTINCT m),'{}') FROM (SELECT unnest(t.instructions_hashes||EXCLUDED.instructions_hashes) AS m LIMIT 8) x),
 tools_hashes=(SELECT coalesce(array_agg(DISTINCT m),'{}') FROM (SELECT unnest(t.tools_hashes||EXCLUDED.tools_hashes) AS m LIMIT 8) x),
 tools=CASE WHEN EXCLUDED.last_at>=t.last_at THEN EXCLUDED.tools ELSE t.tools END,
 sample_request_id=CASE WHEN EXCLUDED.last_at>=t.last_at AND EXCLUDED.sample_request_id<>'' THEN EXCLUDED.sample_request_id ELSE t.sample_request_id END,
 first_at=least(t.first_at,EXCLUDED.first_at),last_at=greatest(t.last_at,EXCLUDED.last_at),requests=t.requests+EXCLUDED.requests`,
			k.team, k.org, k.agent, k.version, f.Declared != "", f.Model, f.InstructionsHash, f.ToolsHash, tools, a.request, a.first, a.last, a.n)
	}
	return s.pool.SendBatch(ctx, b).Close()
}

// AgentVersions reads the catalogue of one agent in the reader's teams.
func (s *Store) AgentVersions(ctx context.Context, teams []string, agent string, team string) ([]AgentVersionRow, error) {
	out := []AgentVersionRow{}
	if teams != nil && len(teams) == 0 {
		return out, nil
	}
	args := []any{agent}
	where := "agent=$1"
	if team != "" {
		args = append(args, team)
		where += fmt.Sprintf(" AND team_id=$%d", len(args))
	}
	if teams != nil {
		args = append(args, teams)
		where += " AND " + teamRows("team_id", "organization_id", fmt.Sprintf("$%d", len(args)))
	}
	rows, err := s.pool.Query(ctx, `SELECT team_id,organization_id,agent,version,declared,models,instructions_hashes,tools_hashes,tools,sample_request_id,first_at,last_at,requests FROM gateway_agent_versions WHERE `+where+` ORDER BY last_at DESC LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r AgentVersionRow
		if err := rows.Scan(&r.TeamID, &r.OrganizationID, &r.Agent, &r.Version, &r.Declared, &r.Models, &r.InstructionsHashes, &r.ToolsHashes, &r.Tools, &r.SampleRequestID, &r.FirstAt, &r.LastAt, &r.Requests); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AgentFigure is one agent (or one version of it) over a time range.
type AgentFigure struct {
	TeamID    string    `json:"team_id"`
	Agent     string    `json:"agent"`
	Version   string    `json:"version,omitempty"`
	Requests  int64     `json:"requests"`
	Errors    int64     `json:"errors"`
	Spans     int64     `json:"spans"`
	Versions  int64     `json:"versions"`
	P95US     int64     `json:"p95_duration_us"`
	Tokens    *int64    `json:"tokens,omitempty"`
	CostState string    `json:"cost_state,omitempty"`
	CostUSD   *string   `json:"cost_usd,omitempty"`
	FirstAt   time.Time `json:"first_at"`
	LastAt    time.Time `json:"last_at"`
}

// AgentBucket is one agent's requests in one step of the time series.
type AgentBucket struct {
	TeamID   string    `json:"team_id"`
	Agent    string    `json:"agent"`
	At       time.Time `json:"at"`
	Requests int64     `json:"requests"`
	Errors   int64     `json:"errors"`
}

const pgAgentAttr = "coalesce(attributes->>'agent','')"

func agentWhere(q TraceQuery, agent string, args *[]any) string {
	arg := func(v any) string { *args = append(*args, v); return fmt.Sprintf("$%d", len(*args)) }
	where := "kind='request' AND started_at >= " + arg(q.From) + " AND started_at < " + arg(q.To) + " AND " + pgAgentAttr + "<>''"
	if q.Teams != nil {
		where += " AND " + teamRows("team_id", "organization_id", arg(q.Teams))
	}
	if agent != "" {
		where += " AND " + pgAgentAttr + "=" + arg(agent)
	}
	return where
}

// AgentFigures reads the agents of a range (agent "" for every agent, by
// team and agent) or the versions of one agent (by team and version).
func (s *Store) AgentFigures(ctx context.Context, q TraceQuery, agent string) ([]AgentFigure, error) {
	out := []AgentFigure{}
	if q.Teams != nil && len(q.Teams) == 0 {
		return out, nil
	}
	args := []any{}
	where := agentWhere(q, agent, &args)
	version := "''"
	if agent != "" {
		version = "coalesce(attributes->>'agent_version','')"
	}
	rows, err := s.pool.Query(ctx, `WITH r AS (SELECT team_id,trace_id,`+pgAgentAttr+` AS agent,`+version+` AS version,coalesce(attributes->>'agent_version','') AS v,status,duration_us,cost_state,cost_usd,input_tokens,output_tokens,started_at FROM gateway_spans WHERE `+where+`),
 sp AS (SELECT a.team_id,a.agent,a.version,sum(t.spans) AS spans FROM (SELECT DISTINCT team_id,trace_id,agent,version FROM r) a JOIN gateway_trace_summaries t ON t.team_id=a.team_id AND t.trace_id=a.trace_id GROUP BY 1,2,3)
SELECT r.team_id,r.agent,r.version,count(*),count(*) FILTER (WHERE status='error'),coalesce(max(sp.spans),0),count(DISTINCT v),
 coalesce(floor(percentile_cont(0.95) WITHIN GROUP (ORDER BY duration_us))::bigint,0),
 CASE WHEN count(*) FILTER (WHERE input_tokens IS NOT NULL OR output_tokens IS NOT NULL)=0 THEN NULL ELSE sum(coalesce(input_tokens,0)+coalesce(output_tokens,0)) END::bigint,
 `+pgCostStateOf+`,sum(cost_usd)::text,min(started_at),max(started_at)
 FROM r LEFT JOIN sp ON sp.team_id=r.team_id AND sp.agent=r.agent AND sp.version=r.version GROUP BY r.team_id,r.agent,r.version ORDER BY max(started_at) DESC LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var f AgentFigure
		if err := rows.Scan(&f.TeamID, &f.Agent, &f.Version, &f.Requests, &f.Errors, &f.Spans, &f.Versions, &f.P95US, &f.Tokens, &f.CostState, &f.CostUSD, &f.FirstAt, &f.LastAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// AgentSeries counts the agents' requests per step of the range.
func (s *Store) AgentSeries(ctx context.Context, q TraceQuery, step time.Duration) ([]AgentBucket, error) {
	out := []AgentBucket{}
	if q.Teams != nil && len(q.Teams) == 0 {
		return out, nil
	}
	args := []any{}
	where := agentWhere(q, "", &args)
	args = append(args, fmt.Sprintf("%d seconds", int64(step/time.Second)), q.From)
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`SELECT team_id,%s,date_bin($%d::interval,started_at,$%d::timestamptz) AS b,count(*),count(*) FILTER (WHERE status='error') FROM gateway_spans WHERE %s GROUP BY 1,2,3 ORDER BY 3`, pgAgentAttr, len(args)-1, len(args), where), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b AgentBucket
		if err := rows.Scan(&b.TeamID, &b.Agent, &b.At, &b.Requests, &b.Errors); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}
