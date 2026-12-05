package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Widen the original JIT constraint to the admitted SAML entity-ID bound.
// Keep migration108 immutable so existing installations upgrade normally.
func migrateFederatedIssuerCapacity(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `ALTER TABLE gateway_federated_identities
 DROP CONSTRAINT gateway_federated_identities_issuer_check;
 ALTER TABLE gateway_federated_identities
 ADD CONSTRAINT gateway_federated_identities_issuer_check CHECK(char_length(issuer) BETWEEN 1 AND 2048);
 INSERT INTO gateway_schema_migrations(version) VALUES(115)`)
	return err
}
