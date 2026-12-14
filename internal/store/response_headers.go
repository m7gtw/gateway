package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

// migrateResponseHeadersPolicy (migration 453) lets gateway_policy_overrides
// hold the runtime policy of server.response_headers, which the admin API
// and the console set. Only the CHECK on the block name changes, replaced
// NOT VALID like migration 452's: every stored name already satisfies the
// wider set, so no scan of the table under an exclusive lock is needed, and
// no row is read or rewritten.
func migrateResponseHeadersPolicy(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=453)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_policy_overrides DROP CONSTRAINT gateway_policy_overrides_name_check;
ALTER TABLE gateway_policy_overrides ADD CONSTRAINT gateway_policy_overrides_name_check CHECK(name IN('management_mcp','artifacts','response_headers')) NOT VALID;
INSERT INTO gateway_schema_migrations(version) VALUES(453)`)
	return e
}

// responseHeadersPolicyName names the server.response_headers policy in
// gateway_policy_overrides.
const responseHeadersPolicyName = "response_headers"

// responseHeadersOverride reads the runtime policy of server.response_headers.
func responseHeadersOverride(ctx context.Context, tx pgx.Tx) (*config.ResponseHeadersPolicy, error) {
	return policyOverride(ctx, tx, responseHeadersPolicyName, func(p *config.ResponseHeadersPolicy) error { return p.Validate() })
}

// SetResponseHeadersPolicy stores (value) or removes (nil) the runtime
// policy of server.response_headers; see setPolicyOverride.
func (s *Store) SetResponseHeadersPolicy(ctx context.Context, value *config.ResponseHeadersPolicy, expected int64, requestID string) (int64, bool, error) {
	return setPolicyOverride(ctx, s, responseHeadersPolicyName, value, config.ResponseHeadersPolicy.Validate, expected, requestID)
}
