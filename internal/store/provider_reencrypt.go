package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var ErrReencryptBusy = errors.New("reencryption requires quiesced writers and exclusive maintenance access")
var ErrReencryptOutcomeUnknown = errors.New("reencryption commit outcome is unknown; check before retiring any key")
var ErrReencryptValue = errors.New("stored ciphertext cannot be safely reencrypted")

const reencryptLockID int64 = 0x47575245454e4301

type ReencryptOptions struct {
	PageSize           int
	MaxCiphertextBytes int64
	Apply              bool
	RequestID          string
}
type ReencryptResult struct {
	Scanned           int64 `json:"scanned"`
	NeedsReencryption int64 `json:"needs_reencryption"`
	AlreadyCurrent    int64 `json:"already_current"`
	Rewritten         int64 `json:"rewritten"`
	Applied           bool  `json:"applied"`
}
type ReencryptTransform func(aad string, ciphertext []byte) (next []byte, alreadyCurrent bool, err error)
type encryptedColumn struct {
	table, column string
	keys          []string
	label         func([]string) string
}

func providerEncryptedColumns() []encryptedColumn {
	return []encryptedColumn{
		{"gateway_provider_credentials", "secret", []string{"provider_id", "credential_id"}, func(k []string) string { return "provider-credential:v1:" + k[0] + ":" + k[1] }},
		{"gateway_provider_overrides", "secret", []string{"id"}, func(k []string) string { return k[0] }},
		{"gateway_alert_channel_overrides", "url_ciphertext", []string{"id"}, func(k []string) string { return "alert-channel:" + k[0] + ":url" }},
		{"gateway_alert_channel_overrides", "secret_ciphertext", []string{"id"}, func(k []string) string { return "alert-channel:" + k[0] + ":secret" }},
		{"gateway_alert_channel_overrides", "previous_secret_ciphertext", []string{"id"}, func(k []string) string { return "alert-channel:" + k[0] + ":secret" }},
		{"gateway_event_webhook_endpoints", "url_ciphertext", []string{"id"}, func(k []string) string { return EventWebhookCredentialLabel(k[0], "url") }},
		{"gateway_event_webhook_endpoints", "secret_ciphertext", []string{"id"}, func(k []string) string { return EventWebhookCredentialLabel(k[0], "secret") }},
		{"gateway_cache_backend_override", "url_ciphertext", []string{"id::text"}, func([]string) string { return "cache-backend:url" }},
		{"gateway_cache_backend_override", "key_ciphertext", []string{"id::text"}, func([]string) string { return "cache-backend:key" }},
		{"gateway_invitation_email_settings", "password_ciphertext", []string{"id::text"}, func([]string) string { return "invitation-email:password" }},
		{"gateway_license_override", "ciphertext", []string{"id::text"}, func([]string) string { return "enterprise-license:v1" }},
		{"gateway_eval_team_captures", "content", []string{"team_id", "request_id", "content_context"}, func(k []string) string { return CaptureAAD(k[2], k[0], k[1]) }},
		{"gateway_eval_reasoning", "ciphertext", []string{"team_id", "id"}, func(k []string) string { return ReasoningAAD(k[0], k[1]) }},
		{"gateway_mcp_team_credentials", "ciphertext", []string{"server_id", "team_id"}, func(k []string) string { return "mcp-credential:" + k[0] + ":" + k[1] }},
		{"gateway_mcp_oauth_clients", "secret_ct", []string{"server_id", "issuer"}, func(k []string) string { return "mcp-oauth-client:" + k[0] + ":" + k[1] }},
		{"gateway_mcp_oauth_flows", "verifier_ct", []string{"encode(state_hash,'hex')", "server_id", "user_id"}, func(k []string) string { return "mcp-oauth-flow:" + k[1] + ":" + k[2] }},
		{"gateway_mcp_user_tokens", "access_ct", []string{"user_id", "server_id"}, func(k []string) string { return "mcp-user-token:" + k[1] + ":" + k[0] + ":access" }},
		{"gateway_mcp_user_tokens", "refresh_ct", []string{"user_id", "server_id"}, func(k []string) string { return "mcp-user-token:" + k[1] + ":" + k[0] + ":refresh" }},
		{"gateway_mcp_user_credentials", "ciphertext", []string{"user_id", "server_id"}, func(k []string) string { return "mcp-user-credential:" + k[1] + ":" + k[0] }},
		{"gateway_native_mfa_factors", "secret_ciphertext", []string{"id", "principal", "kind"}, func(k []string) string { return "native-mfa:v1:" + k[2] + ":" + k[1] + ":" + k[0] }},
	}
}

// ReencryptProviderSecrets takes one snapshot and never migrates a schema. Apply
// is one atomic maintenance transaction. It preserves data/authorization metadata
// and audits only its aggregate completion. The operator must quiesce every writer
// before calling it; completion does not certify absence of future old writers.
func (s *Store) ReencryptProviderSecrets(ctx context.Context, opt ReencryptOptions, transform ReencryptTransform) (result ReencryptResult, err error) {
	if opt.PageSize < 1 || opt.PageSize > 1000 || opt.MaxCiphertextBytes < 1<<20 || opt.MaxCiphertextBytes > 1<<30 || transform == nil || (opt.Apply && opt.RequestID == "") {
		return result, errors.New("invalid reencryption options")
	}
	txopt := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	if opt.Apply {
		txopt.AccessMode = pgx.ReadWrite
	}
	tx, e := s.pool.BeginTx(ctx, txopt)
	if e != nil {
		return result, e
	}
	// Preserve the command deadline during cleanup. pgx discards the connection
	// when rollback cannot complete, so cancellation cannot leave a pooled
	// transaction or make cleanup outlive an unbounded context.
	defer tx.Rollback(ctx)
	var version int64
	if opt.Apply {
		if e = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE NOWAIT`).Scan(&version); e != nil {
			return result, reencryptLockError(e)
		}
		var locked bool
		if e = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, reencryptLockID).Scan(&locked); e != nil {
			return result, reencryptLockError(e)
		}
		if !locked {
			return result, ErrReencryptBusy
		}
		for _, table := range []string{"gateway_alert_channel_overrides", "gateway_cache_backend_override", "gateway_eval_reasoning", "gateway_eval_team_captures", "gateway_event_webhook_endpoints", "gateway_license_override", "gateway_mcp_oauth_clients", "gateway_mcp_oauth_flows", "gateway_mcp_team_credentials", "gateway_mcp_user_credentials", "gateway_mcp_user_tokens", "gateway_native_mfa_factors", "gateway_provider_overrides", "gateway_provider_credentials"} {
			if _, e = tx.Exec(ctx, "LOCK TABLE "+table+" IN EXCLUSIVE MODE NOWAIT"); e != nil {
				return result, reencryptLockError(e)
			}
		}
	}
	for _, column := range providerEncryptedColumns() {
		if e = reencryptColumn(ctx, tx, column, opt, transform, &result); e != nil {
			result.Rewritten = 0
			return result, e
		}
	}
	if !opt.Apply {
		return result, nil
	}
	if _, e = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version)VALUES('provider_key.reencrypt','provider_keyring','cli',$1,$2)`, opt.RequestID, version); e != nil {
		result.Rewritten = 0
		return result, e
	}
	if e = tx.Commit(ctx); e != nil {
		result.Rewritten = 0
		return result, ErrReencryptOutcomeUnknown
	}
	result.Applied = true
	return result, nil
}

type cipherKey struct {
	parts []string
	size  int64
}

func reencryptColumn(ctx context.Context, tx pgx.Tx, c encryptedColumn, opt ReencryptOptions, transform ReencryptTransform, result *ReencryptResult) error {
	keys := strings.Join(c.keys, ",")
	var after []string
	for {
		var args []any
		where := c.column + " IS NOT NULL"
		if after != nil {
			holders := make([]string, len(after))
			for i, v := range after {
				args = append(args, v)
				holders[i] = fmt.Sprintf("$%d", i+1)
			}
			where += " AND (" + keys + ")>(" + strings.Join(holders, ",") + ")"
		}
		args = append(args, opt.PageSize)
		rows, e := tx.Query(ctx, "SELECT "+keys+",octet_length("+c.column+") FROM "+c.table+" WHERE "+where+" ORDER BY "+keys+fmt.Sprintf(" LIMIT $%d", len(args)), args...)
		if e != nil {
			return fmt.Errorf("reencryption inventory unavailable: %s.%s", c.table, c.column)
		}
		page := make([]cipherKey, 0, opt.PageSize)
		for rows.Next() {
			row := cipherKey{parts: make([]string, len(c.keys))}
			dest := make([]any, len(c.keys)+1)
			for i := range row.parts {
				dest[i] = &row.parts[i]
			}
			dest[len(c.keys)] = &row.size
			if e = rows.Scan(dest...); e != nil {
				rows.Close()
				return ErrReencryptValue
			}
			if row.size > opt.MaxCiphertextBytes {
				rows.Close()
				return fmt.Errorf("%w: %s.%s exceeds configured ciphertext bound", ErrReencryptValue, c.table, c.column)
			}
			page = append(page, row)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return e
		}
		if len(page) == 0 {
			return nil
		}
		for _, row := range page {
			conditions := make([]string, len(c.keys))
			values := make([]any, len(c.keys))
			for i, k := range c.keys {
				conditions[i] = fmt.Sprintf("%s=$%d", k, i+1)
				values[i] = row.parts[i]
			}
			predicate := strings.Join(conditions, " AND ")
			// CASE prevents an oversized value from crossing the protocol even if a
			// corrupt database changed it outside the supported writer contract.
			values = append(values, opt.MaxCiphertextBytes)
			var cipher []byte
			var size int64
			e = tx.QueryRow(ctx, "SELECT CASE WHEN octet_length("+c.column+fmt.Sprintf(")<=$%d THEN ", len(values))+c.column+" ELSE NULL END,octet_length("+c.column+") FROM "+c.table+" WHERE "+predicate, values...).Scan(&cipher, &size)
			if e != nil || size > opt.MaxCiphertextBytes {
				return fmt.Errorf("%w: %s.%s", ErrReencryptValue, c.table, c.column)
			}
			next, current, e := transform(c.label(row.parts), cipher)
			if e != nil {
				return fmt.Errorf("%w: %s.%s authentication failed", ErrReencryptValue, c.table, c.column)
			}
			if !current && int64(len(next)) > opt.MaxCiphertextBytes {
				return fmt.Errorf("%w: %s.%s rewritten value exceeds configured ciphertext bound", ErrReencryptValue, c.table, c.column)
			}
			result.Scanned++
			if current {
				result.AlreadyCurrent++
			} else {
				result.NeedsReencryption++
				if opt.Apply {
					updateArgs := append([]any{}, values[:len(c.keys)]...)
					updateArgs = append(updateArgs, next)
					if _, e = tx.Exec(ctx, "UPDATE "+c.table+" SET "+c.column+fmt.Sprintf("=$%d WHERE ", len(updateArgs))+predicate, updateArgs...); e != nil {
						return fmt.Errorf("reencryption update failed: %s.%s", c.table, c.column)
					}
					result.Rewritten++
				}
			}
			clear(cipher)
			if !current {
				clear(next)
			}
		}
		after = page[len(page)-1].parts
	}
}

func reencryptLockError(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "55P03" {
		return ErrReencryptBusy
	}
	return safePostgresError("reencryption maintenance lock", err)
}
