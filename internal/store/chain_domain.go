package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// The domain strings of the audit and MCP execution hash chains. Entries
// sealed before the product took its current name hash the earlier domain;
// each chain head records the first sequence number sealed under the current
// one (domain_cutover_seq). An entry below the cutover verifies only under
// the earlier domain and an entry at or above it only under the current one,
// so existing chains keep verifying and this code never seals an entry under
// the earlier domain after the cutover. A NULL cutover is a chain an earlier
// release sealed: every entry so far hashes the earlier domain, and the first
// seal that actually writes an entry records the cutover under the chain lock.
//
// The cutover is set once, at the position after the last sealed entry: a
// trigger refuses to change or clear it and to set it anywhere else (inside
// the sealed entries, or ahead, which would seal the entries in between
// under the earlier domain). That guards against a bug
// or a mistaken statement, not against someone who can rewrite the database:
// like the rest of the chain, which is unkeyed, such a rewrite is caught only
// by a position and hash kept outside the database (the verifier's expect).
//
// Rolling upgrade. Migration 410 renames both chain heads (to
// gateway_audit_chain_head and gateway_mcp_execution_chain_head), so a
// replica of an earlier release, which knows neither the cutover nor the new
// names, fails its seal, verification and purge with an error until it is
// replaced: it can neither seal under the earlier domain after the cutover
// nor report entries of the current domain as altered.
//
// domain_version is the newest domain scheme a chain was sealed under. This
// code knows version 1 (the earlier domain below the cutover, the current one
// from it); a release that changes the domain again raises it, and this code
// then refuses to seal, verify or purge that chain (ErrChainDomainNewer)
// instead of reading entries it cannot hash as tampered.
const (
	chainDomain = "m7gtw."
	// legacyChainDomain is the earlier short product name, kept only to verify
	// entries sealed before the cutover. scripts/check-product-name/main.go allows
	// it in this file and in its test, nowhere else.
	legacyChainDomain = "aigw."
	// chainDomainVersion is the newest domain_version this code can hash.
	chainDomainVersion = 1
)

// ErrChainDomainNewer: a newer release sealed the chain under a domain this
// code does not know, so it neither extends nor judges it.
var ErrChainDomainNewer = errors.New("the hash chain was sealed under a newer domain scheme: this replica neither seals, verifies nor purges it; upgrade it")

// chainDomainFor is the domain the entry at seq hashes.
func chainDomainFor(seq int64, cutover *int64) string {
	if cutover == nil || seq < *cutover {
		return legacyChainDomain
	}
	return chainDomain
}

// checkChainDomainVersion refuses a chain a newer domain scheme sealed.
func checkChainDomainVersion(head auditChainHead) error {
	if head.DomainVersion > chainDomainVersion {
		return ErrChainDomainNewer
	}
	return nil
}

// recordChainCutover starts the current domain at the next position of a
// chain an earlier release sealed; a no-op once the cutover is recorded. The
// caller holds the chain lock and the head row, and calls it only when it is
// about to seal an entry at that position in the same transaction.
func recordChainCutover(ctx context.Context, tx pgx.Tx, table string, head *auditChainHead) error {
	if head.Cutover != nil {
		return nil
	}
	next := head.Seq + 1
	tag, err := tx.Exec(ctx, `UPDATE `+table+` SET domain_cutover_seq=$1 WHERE id=1 AND domain_cutover_seq IS NULL`, next)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("%s: the domain cutover was not recorded (%d rows changed)", table, tag.RowsAffected())
	}
	head.Cutover = &next
	return nil
}

func migrateChainDomainCutover(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=410)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_audit_chain RENAME TO gateway_audit_chain_head;
	ALTER TABLE gateway_mcp_execution_chain RENAME TO gateway_mcp_execution_chain_head;
	ALTER TABLE gateway_audit_chain_head
		ADD COLUMN domain_cutover_seq BIGINT CHECK(domain_cutover_seq IS NULL OR domain_cutover_seq>=1),
		ADD COLUMN domain_version SMALLINT NOT NULL DEFAULT 1 CHECK(domain_version>=1);
	ALTER TABLE gateway_mcp_execution_chain_head
		ADD COLUMN domain_cutover_seq BIGINT CHECK(domain_cutover_seq IS NULL OR domain_cutover_seq>=1),
		ADD COLUMN domain_version SMALLINT NOT NULL DEFAULT 1 CHECK(domain_version>=1);
	CREATE FUNCTION gateway_chain_domain_guard() RETURNS trigger LANGUAGE plpgsql AS $guard$
	BEGIN
		IF OLD.domain_cutover_seq IS NOT NULL AND NEW.domain_cutover_seq IS DISTINCT FROM OLD.domain_cutover_seq THEN
			RAISE EXCEPTION 'the chain domain cutover is recorded once and never changes' USING ERRCODE = 'check_violation';
		END IF;
		IF OLD.domain_cutover_seq IS NULL AND NEW.domain_cutover_seq IS NOT NULL AND NEW.domain_cutover_seq <> OLD.seq + 1 THEN
			RAISE EXCEPTION 'the chain domain cutover starts at the next position of the chain' USING ERRCODE = 'check_violation';
		END IF;
		IF NEW.domain_version < OLD.domain_version THEN
			RAISE EXCEPTION 'the chain domain version never goes back' USING ERRCODE = 'check_violation';
		END IF;
		RETURN NEW;
	END
	$guard$;
	CREATE TRIGGER gateway_audit_chain_domain_guard BEFORE UPDATE ON gateway_audit_chain_head
		FOR EACH ROW EXECUTE FUNCTION gateway_chain_domain_guard();
	CREATE TRIGGER gateway_mcp_execution_chain_domain_guard BEFORE UPDATE ON gateway_mcp_execution_chain_head
		FOR EACH ROW EXECUTE FUNCTION gateway_chain_domain_guard();
	INSERT INTO gateway_schema_migrations(version) VALUES(410)`)
	return e
}
