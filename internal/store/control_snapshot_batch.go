package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/m7gtw/gateway/internal/config"
)

// The control snapshot is some forty readers, each one or a few
// statements, read in one repeatable-read transaction. Run one statement
// at a time they cost about 86 round trips on a connection that has not
// prepared them yet (the first read of a replica), about 13 s against a
// database 150 ms away: more than the default startup_timeout, so a
// replica far from its database could never boot.
//
// The readers stay as they are (the other paths that call them keep
// working on a plain transaction) and run against snapshotTx, which
// answers their queries from results fetched in one pipelined batch. A
// query not fetched yet is a miss: the reader fails, the miss is recorded,
// and once every reader has run, all the misses of the pass go to the
// database in one batch and the readers that missed run again. A reader
// whose queries depend on an earlier answer (the catalog archive reads the
// database clock, then the rows before it) needs one more pass per step, so
// the read is a few batches whatever the number of rows or readers.
// Everything runs in the same transaction, so every answer comes from the
// same snapshot as before.

// controlSnapshotRounds bounds the batches of one read; a reader that
// still misses after them (its arguments never repeat, say) runs on the
// transaction itself, so the bound only costs round trips, never a wrong
// answer.
const controlSnapshotRounds = 6

// controlSnapshotPrefetchLimit bounds the queries remembered for the next
// read.
const controlSnapshotPrefetchLimit = 256

// controlSnapshotStep reads one part of the snapshot into snap.
type controlSnapshotStep func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) error

// controlSnapshotSteps are the snapshot's readers in the order the
// sequential read ran them: the first error in this order is the one
// returned.
var controlSnapshotSteps = []controlSnapshotStep{
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) error {
		if err := tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1`).Scan(&snap.Version); err != nil {
			return err
		}
		return nil
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.Models, err = modelOverrides(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.Providers, err = providerOverrides(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.MCP, err = mcpOverrides(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.Features, err = featureOverrides(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.RatePolicies, err = ratePolicyOverrides(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.PriceBook, err = priceBookOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.UsageTags, err = usageTagPolicyOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.CatalogArchive, err = catalogArchiveSnapshot(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.BootSettings, err = bootSettingsOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.DatabaseStepBounds, snap.DatabaseStepBoundsIgnored, err = databaseSettingsOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.LogDestinationPolicy, err = logDestinationPolicyOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.RealtimePolicy, err = realtimePolicyOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.AskAI, err = askAISettingsOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.LoggingLevel, err = loggingOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.StreamClocks, err = streamClocksOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.Resiliency, err = resiliencyOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.LicenseCiphertext, err = licenseOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.CostAdjustments, err = costAdjustmentsOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.CacheBackend, err = cacheBackendOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.AccessGroups, err = accessGroupOverrides(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.Branding, err = brandingOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.LocalInference, err = localInferenceOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.AlertChannels, err = alertChannelOverrides(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.Guardrails, err = guardrailOverrides(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.Agents, err = agentOverrides(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.Policies, err = guardrailPolicyOverrides(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.Panic, err = panicState(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.ModelRegistry, err = modelRegistryOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.ModelRankings, err = modelRankingsOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.SpanStore, err = spanStoreOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.OTLPIngest, err = otlpIngestOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.MCPApps, err = mcpAppsOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.ManagementMCP, err = managementMCPOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.Artifacts, err = artifactsOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.ResponseHeaders, err = responseHeadersOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.SAML, err = samlSettingsOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.FederatedMFA, err = federatedMFASnapshot(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.OIDCProviders, err = oidcProviderSnapshot(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.KeySecurity, err = keySecurityOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.ManagedKeyCache, err = managedKeyCacheOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.LocalMFA, err = localMFAOverride(ctx, tx)
		return err
	},
	func(ctx context.Context, tx pgx.Tx, snap *ControlSnapshot) (err error) {
		snap.PublicHub, err = publicHubOverride(ctx, tx)
		return err
	},
}

// readControlSnapshot runs every step against tx, batching their queries;
// prefetch are queries to fetch before the first pass (the previous read's).
// It returns the snapshot and the argument-free queries it fetched, in
// order, for the next read's prefetch.
func readControlSnapshot(ctx context.Context, tx pgx.Tx, prefetch []snapshotQuery) (ControlSnapshot, []snapshotQuery, error) {
	cache := &snapshotCache{typeMap: tx.Conn().TypeMap(), results: map[string]*snapshotResult{}, pending: map[string]bool{}}
	if len(prefetch) > 0 {
		cache.misses = append(cache.misses, prefetch...)
		if err := cache.fetch(ctx, tx); err != nil {
			return ControlSnapshot{}, nil, err
		}
	}
	var snap ControlSnapshot
	errs := make([]error, len(controlSnapshotSteps))
	pending := make([]int, len(controlSnapshotSteps))
	for i := range pending {
		pending[i] = i
	}
	var direct []int
	for round := 0; len(pending) > 0; round++ {
		next := pending[:0:0]
		for _, i := range pending {
			view := &snapshotTx{cache: cache, raw: tx}
			err := controlSnapshotSteps[i](ctx, view, &snap)
			switch {
			case view.direct:
				direct = append(direct, i)
			case view.missed:
				// Whatever the step returned is discarded: a step that
				// swallowed the miss still read nothing yet.
				next = append(next, i)
			default:
				errs[i] = err
			}
		}
		pending = next
		if len(pending) == 0 {
			break
		}
		if round+1 == controlSnapshotRounds {
			direct = append(direct, pending...)
			break
		}
		if err := cache.fetch(ctx, tx); err != nil {
			return ControlSnapshot{}, nil, err
		}
	}
	// A step that used what the cache cannot serve, or never settled, reads
	// on the transaction itself, one statement at a time as before.
	for _, i := range direct {
		errs[i] = controlSnapshotSteps[i](ctx, tx, &snap)
	}
	for _, err := range errs {
		if err != nil {
			return ControlSnapshot{}, nil, err
		}
	}
	return snap, cache.argumentFree(), nil
}

// errSnapshotMiss fails a reader whose query is not fetched yet; it never
// leaves readControlSnapshot.
var errSnapshotMiss = errors.New("control snapshot query not fetched yet")

// snapshotQuery is one statement of the snapshot and its arguments.
type snapshotQuery struct {
	key  string
	sql  string
	args []any
}

// snapshotResult is a fetched statement's answer, kept to be replayed.
type snapshotResult struct {
	fields []pgconn.FieldDescription
	rows   [][][]byte
	tag    pgconn.CommandTag
}

// snapshotCache is the answers fetched so far in one read and the misses
// of the current pass.
type snapshotCache struct {
	typeMap *pgtype.Map
	results map[string]*snapshotResult
	// order is the fetched queries in the order they were sent.
	order   []snapshotQuery
	misses  []snapshotQuery
	pending map[string]bool
}

// snapshotKey identifies a statement and its arguments. Each argument is
// its type and its JSON encoding, length-prefixed, so two different
// argument lists never share a key (["a b"] and ["a","b"] rendered alike
// with %v) and a pointer is keyed by the value it points to, not its
// address. A time is encoded without its monotonic reading, so the database
// clock a reader passes on compares equal across passes. A value JSON
// cannot encode falls back to %#v.
func snapshotKey(sql string, args []any) string {
	var b strings.Builder
	b.WriteString(sql)
	for _, a := range args {
		if t, ok := a.(time.Time); ok {
			a = t.Round(0)
		}
		value, err := json.Marshal(a)
		if err != nil {
			value = fmt.Appendf(nil, "%#v", a)
		}
		fmt.Fprintf(&b, "\x00%T\x00%d:%s", a, len(value), value)
	}
	return b.String()
}

// lookup answers a query from the cache, or records it as a miss.
func (c *snapshotCache) lookup(sql string, args []any) (*snapshotResult, bool) {
	key := snapshotKey(sql, args)
	if r, ok := c.results[key]; ok {
		return r, true
	}
	if !c.pending[key] {
		c.pending[key] = true
		c.misses = append(c.misses, snapshotQuery{key: key, sql: sql, args: args})
	}
	return nil, false
}

// fetch sends every miss in one pipelined batch and keeps the answers. The
// first statement that fails aborts the transaction, as it did read one at
// a time; its error is the one returned.
func (c *snapshotCache) fetch(ctx context.Context, tx pgx.Tx) error {
	misses := c.misses
	c.misses = nil
	clear(c.pending)
	if len(misses) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, q := range misses {
		batch.Queue(q.sql, q.args...)
	}
	results := tx.SendBatch(ctx, batch)
	for _, q := range misses {
		r, err := readSnapshotResult(results)
		if err != nil {
			_ = results.Close()
			return err
		}
		c.results[q.key] = r
		c.order = append(c.order, q)
	}
	return results.Close()
}

func readSnapshotResult(results pgx.BatchResults) (*snapshotResult, error) {
	rows, err := results.Query()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	r := &snapshotResult{fields: append([]pgconn.FieldDescription(nil), rows.FieldDescriptions()...)}
	for rows.Next() {
		raw := rows.RawValues()
		row := make([][]byte, len(raw))
		for i, v := range raw {
			if v != nil {
				// The connection reuses its read buffer for the next row.
				row[i] = append(make([]byte, 0, len(v)), v...)
			}
		}
		r.rows = append(r.rows, row)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	r.tag = rows.CommandTag()
	return r, nil
}

// argumentFree is the fetched queries without arguments, in the order they
// were sent, for the next read to fetch in its first batch. A query with
// arguments (the catalog rows before this read's database clock) would
// fetch a stale answer, possibly a large one, so it is left out.
func (c *snapshotCache) argumentFree() []snapshotQuery {
	out := []snapshotQuery{}
	for _, q := range c.order {
		if len(q.args) == 0 && len(out) < controlSnapshotPrefetchLimit {
			out = append(out, q)
		}
	}
	return out
}

// snapshotTx is the transaction one step of one pass sees: queries are
// answered from the cache, and what the cache cannot serve goes to the
// real transaction and marks the step to run on it directly.
type snapshotTx struct {
	cache  *snapshotCache
	raw    pgx.Tx
	missed bool
	direct bool
}

var _ pgx.Tx = (*snapshotTx)(nil)

func (t *snapshotTx) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	if t.direct {
		return &replayRows{err: errSnapshotMiss, closed: true}, errSnapshotMiss
	}
	r, ok := t.cache.lookup(sql, args)
	if !ok {
		t.missed = true
		return &replayRows{err: errSnapshotMiss, closed: true}, errSnapshotMiss
	}
	return &replayRows{result: r, typeMap: t.cache.typeMap, at: -1}, nil
}

func (t *snapshotTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	rows, _ := t.Query(ctx, sql, args...)
	return replayRow{rows.(*replayRows)}
}

// The rest is not a read the cache can answer: it goes to the real
// transaction, and the step runs again on it once the batched passes end.

func (t *snapshotTx) Begin(ctx context.Context) (pgx.Tx, error) {
	t.direct = true
	return t.raw.Begin(ctx)
}

func (t *snapshotTx) Commit(ctx context.Context) error {
	t.direct = true
	return errors.New("a control snapshot reader cannot end the snapshot's transaction")
}

func (t *snapshotTx) Rollback(ctx context.Context) error {
	t.direct = true
	return errors.New("a control snapshot reader cannot end the snapshot's transaction")
}

func (t *snapshotTx) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, src pgx.CopyFromSource) (int64, error) {
	t.direct = true
	return t.raw.CopyFrom(ctx, table, columns, src)
}

func (t *snapshotTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	t.direct = true
	return t.raw.SendBatch(ctx, b)
}

func (t *snapshotTx) LargeObjects() pgx.LargeObjects {
	t.direct = true
	return t.raw.LargeObjects()
}

func (t *snapshotTx) Prepare(ctx context.Context, name, sql string) (*pgconn.StatementDescription, error) {
	t.direct = true
	return t.raw.Prepare(ctx, name, sql)
}

func (t *snapshotTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	t.direct = true
	return t.raw.Exec(ctx, sql, args...)
}

func (t *snapshotTx) Conn() *pgx.Conn {
	t.direct = true
	return t.raw.Conn()
}

// replayRows replays a fetched answer with pgx's own scanning, as the
// connection's rows would.
type replayRows struct {
	result  *snapshotResult
	typeMap *pgtype.Map
	at      int
	err     error
	closed  bool
}

func (r *replayRows) Close() { r.closed = true }

func (r *replayRows) Err() error { return r.err }

func (r *replayRows) CommandTag() pgconn.CommandTag {
	if r.result == nil {
		return pgconn.CommandTag{}
	}
	return r.result.tag
}

func (r *replayRows) FieldDescriptions() []pgconn.FieldDescription {
	if r.result == nil {
		return nil
	}
	return r.result.fields
}

func (r *replayRows) Next() bool {
	if r.closed || r.err != nil {
		return false
	}
	r.at++
	if r.at >= len(r.result.rows) {
		r.closed = true
		return false
	}
	return true
}

func (r *replayRows) fail(err error) error {
	if r.err == nil {
		r.err = err
	}
	r.closed = true
	return err
}

func (r *replayRows) current() ([][]byte, error) {
	if r.result == nil || r.at < 0 || r.at >= len(r.result.rows) {
		return nil, r.fail(errors.New("no row to read"))
	}
	return r.result.rows[r.at], nil
}

func (r *replayRows) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	values, err := r.current()
	if err != nil {
		return err
	}
	if len(dest) == 1 {
		if scanner, ok := dest[0].(pgx.RowScanner); ok {
			if err := scanner.ScanRow(r); err != nil {
				return r.fail(err)
			}
			return nil
		}
	}
	if err := pgx.ScanRow(r.typeMap, r.result.fields, values, dest...); err != nil {
		return r.fail(err)
	}
	return nil
}

func (r *replayRows) Values() ([]any, error) {
	values, err := r.current()
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(values))
	for i, buf := range values {
		fd := r.result.fields[i]
		switch {
		case buf == nil:
			out = append(out, nil)
		default:
			if dt, ok := r.typeMap.TypeForOID(fd.DataTypeOID); ok {
				v, err := dt.Codec.DecodeValue(r.typeMap, fd.DataTypeOID, fd.Format, buf)
				if err != nil {
					return nil, r.fail(err)
				}
				out = append(out, v)
			} else if fd.Format == pgx.TextFormatCode {
				out = append(out, string(buf))
			} else {
				out = append(out, append([]byte(nil), buf...))
			}
		}
	}
	return out, nil
}

func (r *replayRows) RawValues() [][]byte {
	values, _ := r.current()
	return values
}

func (r *replayRows) Conn() *pgx.Conn { return nil }

func (r *replayRows) TypeMap() *pgtype.Map { return r.typeMap }

// replayRow is QueryRow's answer: the first row, or pgx.ErrNoRows.
type replayRow struct{ rows *replayRows }

func (r replayRow) Scan(dest ...any) error {
	if err := r.rows.Err(); err != nil {
		return err
	}
	if !r.rows.Next() {
		if err := r.rows.Err(); err != nil {
			return err
		}
		return pgx.ErrNoRows
	}
	_ = r.rows.Scan(dest...)
	r.rows.Close()
	return r.rows.Err()
}

// modelOverrides, providerOverrides, mcpOverrides, featureOverrides and
// ratePolicyOverrides are the snapshot's first readers, as they ran inline.

func modelOverrides(ctx context.Context, tx pgx.Tx) (map[string]config.Model, error) {
	rows, err := tx.Query(ctx, `SELECT id, body FROM gateway_model_overrides`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	models := map[string]config.Model{}
	for rows.Next() {
		var id string
		var raw []byte
		var model config.Model
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &model); err != nil {
			return nil, err
		}
		if model.ID != id {
			return nil, fmt.Errorf("model override ID mismatch: %s", id)
		}
		models[id] = model
	}
	return models, rows.Err()
}

func providerOverrides(ctx context.Context, tx pgx.Tx) (map[string]ProviderOverride, error) {
	rows, err := tx.Query(ctx, `SELECT id,body,secret FROM gateway_provider_overrides`)
	if err != nil {
		return nil, err
	}
	providers := map[string]ProviderOverride{}
	for rows.Next() {
		var id string
		var raw, secret []byte
		var p config.Provider
		if err := rows.Scan(&id, &raw, &secret); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			rows.Close()
			return nil, err
		}
		if p.ID != id {
			rows.Close()
			return nil, fmt.Errorf("provider override ID mismatch: %s", id)
		}
		providers[id] = ProviderOverride{Provider: p, Secret: secret}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT provider_id,credential_id,secret FROM gateway_provider_credentials ORDER BY provider_id,credential_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var providerID, credentialID string
		var cipher []byte
		if err = rows.Scan(&providerID, &credentialID, &cipher); err != nil {
			return nil, err
		}
		item, ok := providers[providerID]
		if !ok || !item.Provider.HasCredentialPool() || len(item.CredentialSecrets) >= config.MaxProviderCredentials {
			return nil, fmt.Errorf("invalid provider credential rows")
		}
		known := false
		for _, entry := range item.Provider.Credentials {
			if entry.ID == credentialID {
				known = true
				break
			}
		}
		if !known || len(cipher) == 0 {
			return nil, fmt.Errorf("invalid provider credential row")
		}
		if item.CredentialSecrets == nil {
			item.CredentialSecrets = map[string][]byte{}
		}
		item.CredentialSecrets[credentialID] = cipher
		providers[providerID] = item
	}
	return providers, rows.Err()
}

func mcpOverrides(ctx context.Context, tx pgx.Tx) (map[string]config.MCPServer, error) {
	rows, err := tx.Query(ctx, `SELECT id,body FROM gateway_mcp_overrides`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	mcp := map[string]config.MCPServer{}
	for rows.Next() {
		var id string
		var raw []byte
		var server config.MCPServer
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &server); err != nil {
			return nil, err
		}
		if server.ID != id {
			return nil, fmt.Errorf("MCP override ID mismatch: %s", id)
		}
		mcp[id] = server
	}
	return mcp, rows.Err()
}

func featureOverrides(ctx context.Context, tx pgx.Tx) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `SELECT id,enabled FROM gateway_feature_overrides`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	features := map[string]bool{}
	for rows.Next() {
		var id string
		var enabled bool
		if err := rows.Scan(&id, &enabled); err != nil {
			return nil, err
		}
		if !config.RuntimeMutableFeature(id) {
			return nil, unsupportedFeatureOverrideError(id)
		}
		features[id] = enabled
	}
	return features, rows.Err()
}

func ratePolicyOverrides(ctx context.Context, tx pgx.Tx) (map[string]config.RatePolicy, error) {
	rows, err := tx.Query(ctx, `SELECT id,body FROM gateway_rate_policy_overrides`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ratePolicies := map[string]config.RatePolicy{}
	for rows.Next() {
		var id string
		var raw []byte
		var policy config.RatePolicy
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &policy); err != nil {
			return nil, err
		}
		if policy.ID != id {
			return nil, fmt.Errorf("rate policy override ID mismatch: %s", id)
		}
		ratePolicies[id] = policy
	}
	return ratePolicies, rows.Err()
}
