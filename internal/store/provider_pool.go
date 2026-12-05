package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func migrateProviderCredentialPools(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `CREATE TABLE gateway_provider_credentials(provider_id TEXT NOT NULL REFERENCES gateway_provider_overrides(id) ON DELETE CASCADE,credential_id TEXT NOT NULL CHECK(credential_id ~ '^[a-z][a-z0-9_-]{0,63}$'),secret BYTEA NOT NULL CHECK(octet_length(secret)>0),PRIMARY KEY(provider_id,credential_id)); INSERT INTO gateway_schema_migrations(version)VALUES(119)`)
	return err
}

// UpsertProviderCredentials uses the same global CAS/metadata/audit transaction
// as the legacy writer. Missing ciphertext retains only the exact active ID.
func (s *Store) UpsertProviderCredentials(ctx context.Context, p config.Provider, scalar []byte, secrets map[string][]byte, expected int64, requestID string) (int64, error) {
	return s.upsertProviderCredentials(ctx, p, scalar, secrets, expected, requestID)
}
func (s *Store) upsertProviderCredentials(ctx context.Context, p config.Provider, scalar []byte, secrets map[string][]byte, expected int64, requestID string) (int64, error) {
	if config.ValidateProviderAuthOptions(p) != nil || config.ValidateProviderCredentialPool(p, false) != nil || (!p.UsesStaticSecret() && len(scalar) > 0) || (p.HasCredentialPool() && len(scalar) > 0) || len(secrets) > config.MaxProviderCredentials {
		return 0, errors.New("invalid provider credential mutation")
	}
	ids := map[string]bool{}
	for _, v := range p.Credentials {
		ids[v.ID] = true
	}
	for id, cipher := range secrets {
		if !ids[id] || len(cipher) == 0 {
			return 0, errors.New("invalid provider credential ciphertext")
		}
	}
	stored := p
	stored.Credentials = config.CloneProviderCredentials(p.Credentials)
	stored.Network = config.CloneProviderNetwork(p.Network)
	stored.APIKeyEnv = ""
	for i := range stored.Credentials {
		stored.Credentials[i].APIKeyEnv = ""
	}
	body, err := json.Marshal(stored)
	if err != nil {
		return 0, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if err = lockProviderMutationActor(ctx, tx); err != nil {
		return 0, err
	}
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expected {
		return version, ErrConflict
	}
	var previousBody, previousScalar []byte
	err = tx.QueryRow(ctx, `SELECT body,secret FROM gateway_provider_overrides WHERE id=$1 FOR UPDATE`, p.ID).Scan(&previousBody, &previousScalar)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	var previous config.Provider
	exists := err == nil
	if exists && json.Unmarshal(previousBody, &previous) != nil {
		return 0, errors.New("invalid existing provider metadata")
	}
	var prior *config.Provider
	if exists {
		prior = &previous
	}
	if err = checkProviderPoolMutation(ctx, tx, prior, &p); err != nil {
		return 0, err
	}
	if !p.UsesStaticSecret() || p.HasCredentialPool() {
		scalar = nil
	} else if len(scalar) == 0 && exists {
		if !storedProviderUsesStaticSecret(previousBody, previous) || (previous.HasCredentialPool() && p.APIKeyEnv == "") {
			return 0, errors.New("returning to scalar authentication requires a new credential")
		}
		if !previous.HasCredentialPool() {
			scalar = previousScalar
		}
	}
	retained := map[string][]byte{}
	if exists && previous.HasCredentialPool() && storedProviderUsesStaticSecret(previousBody, previous) {
		rows, e := tx.Query(ctx, `SELECT credential_id,secret FROM gateway_provider_credentials WHERE provider_id=$1`, p.ID)
		if e != nil {
			return 0, e
		}
		for rows.Next() {
			var id string
			var cipher []byte
			if e = rows.Scan(&id, &cipher); e != nil {
				rows.Close()
				return 0, e
			}
			retained[id] = cipher
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return 0, e
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_provider_overrides(id,body,secret)VALUES($1,$2,$3)ON CONFLICT(id)DO UPDATE SET body=EXCLUDED.body,secret=EXCLUDED.secret,updated_at=now()`, p.ID, body, scalar); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_provider_credentials WHERE provider_id=$1`, p.ID); err != nil {
		return 0, err
	}
	previousIDs := map[string]bool{}
	for _, v := range previous.Credentials {
		previousIDs[v.ID] = true
	}
	for _, v := range p.Credentials {
		cipher := secrets[v.ID]
		if len(cipher) == 0 && previousIDs[v.ID] {
			cipher = retained[v.ID]
		}
		if len(cipher) == 0 {
			if v.APIKeyEnv == "" {
				return 0, fmt.Errorf("credential %q requires an admitted source", v.ID)
			}
			continue
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_provider_credentials(provider_id,credential_id,secret)VALUES($1,$2,$3)`, p.ID, v.ID, cipher); err != nil {
			return 0, err
		}
	}
	version++
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version)VALUES('provider.upsert',$1,$2,$3,$4)`, p.ID, auditActor(ctx), requestID, version); err != nil {
		return 0, err
	}
	if err = tx.Commit(ctx); err != nil {
		return 0, err
	}
	return version, nil
}
