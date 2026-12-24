package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func migrateKeyOwnership(ctx context.Context, tx pgx.Tx) error {
	var applied bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=465)`).Scan(&applied); err != nil || applied {
		return err
	}
	// migration-guard:data-rewrite The quota state is one row with a bounded policy JSON object. Remove policies using the retired account IDs before dropping the catalog.
	_, err := tx.Exec(ctx, `
UPDATE gateway_quota_state s SET version=version+1, policy_overrides=(
  SELECT coalesce(jsonb_object_agg(p.key,
    CASE WHEN p.value->>'subject'='subjects' AND refs.kept IS NOT NULL
      THEN jsonb_set(p.value,'{subjects}',refs.kept) ELSE p.value END
  ),'{}'::jsonb)
  FROM jsonb_each(s.policy_overrides) p
  LEFT JOIN LATERAL (
    SELECT jsonb_agg(r.ref ORDER BY r.position) FILTER (WHERE r.ref->>'subject'<>'project') AS kept
    FROM jsonb_array_elements(CASE WHEN jsonb_typeof(p.value->'subjects')='array'
      THEN p.value->'subjects' ELSE '[]'::jsonb END) WITH ORDINALITY AS r(ref,position)
  ) refs ON true
  WHERE NOT (
    coalesce(p.value->>'subject'='project',false)
    OR coalesce(p.value->>'subject'='organization' AND p.value->>'subject_id' IN (
      SELECT a.id FROM gateway_quota_accounts a WHERE a.kind='organization'
    ),false)
    OR coalesce(p.value->>'subject'='subjects' AND jsonb_typeof(p.value->'subjects')='array'
      AND (p.value->'subjects') @> '[{"subject":"project"}]'::jsonb AND refs.kept IS NULL,false)
  )
)
WHERE EXISTS (
  SELECT 1 FROM jsonb_each(s.policy_overrides) p WHERE p.value->>'subject'='project'
  OR (p.value->>'subject'='organization' AND p.value->>'subject_id' IN (
    SELECT a.id FROM gateway_quota_accounts a WHERE a.kind='organization'
  ))
  OR (p.value->>'subject'='subjects' AND (p.value->'subjects') @> '[{"subject":"project"}]'::jsonb)
);
DROP TABLE gateway_quota_attributions;
DROP TABLE gateway_quota_accounts;
CREATE TABLE gateway_projects (
  team_id text NOT NULL REFERENCES gateway_teams(id),
  id text NOT NULL CHECK (id ~ '^[a-z][a-z0-9_-]{1,63}$'),
  name text NOT NULL CHECK (octet_length(name) BETWEEN 1 AND 100),
  source text NOT NULL DEFAULT 'console' CHECK (source IN ('console','yaml')),
  version bigint NOT NULL DEFAULT 1,
  disabled boolean NOT NULL DEFAULT false,
  PRIMARY KEY (team_id,id)
);
ALTER TABLE gateway_managed_keys ADD COLUMN created_by text NOT NULL DEFAULT '';
ALTER TABLE gateway_managed_keys ADD COLUMN reason text NOT NULL DEFAULT '';
ALTER TABLE gateway_managed_keys ADD CONSTRAINT gateway_key_reason_bound CHECK (octet_length(reason)<=512) NOT VALID;
ALTER TABLE gateway_managed_keys ADD COLUMN project_id text;
ALTER TABLE gateway_managed_keys ADD CONSTRAINT gateway_key_team_project
  FOREIGN KEY (team_id,project_id) REFERENCES gateway_projects(team_id,id) NOT VALID;
ALTER TABLE gateway_usage_events ADD COLUMN project_id text, ADD COLUMN key_created_by text;
ALTER TABLE gateway_durable_usage ADD COLUMN project_id text, ADD COLUMN key_created_by text;
ALTER TABLE gateway_identity_audit ADD COLUMN key_ownership jsonb;

CREATE FUNCTION gateway_preserve_key_creator() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.created_by IS DISTINCT FROM OLD.created_by THEN
    RAISE EXCEPTION 'key creator is immutable' USING ERRCODE = 'check_violation';
  END IF;
  RETURN NEW;
END;
$$;
CREATE TRIGGER gateway_key_creator_immutable BEFORE UPDATE OF created_by ON gateway_managed_keys
  FOR EACH ROW EXECUTE FUNCTION gateway_preserve_key_creator();

CREATE FUNCTION gateway_audit_key_ownership() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
  snapshot jsonb;
  organization text;
BEGIN
  SELECT jsonb_strip_nulls(jsonb_build_object(
    'organization_id',t.organization_id,'team_id',k.team_id,'project_id',k.project_id,
    'owner',CASE WHEN k.owner_id IS NOT NULL THEN jsonb_build_object('kind',k.owner_kind,'id',k.owner_id) END,
    'created_by',nullif(k.created_by,''),'reason',nullif(k.reason,''),'tags',k.tags)), t.organization_id
    INTO snapshot, organization
    FROM gateway_managed_keys k JOIN gateway_teams t ON t.id=k.team_id WHERE k.id=NEW.target_id;
  IF FOUND THEN
    NEW.key_ownership := snapshot;
    NEW.organization_id := organization;
  END IF;
  RETURN NEW;
END;
$$;
CREATE TRIGGER gateway_identity_audit_key_ownership BEFORE INSERT ON gateway_identity_audit
  FOR EACH ROW WHEN (NEW.action LIKE 'key.%') EXECUTE FUNCTION gateway_audit_key_ownership();

CREATE VIEW gateway_key_ownership AS
SELECT k.id AS key_id, t.id AS key_team_id, t.organization_id,
  coalesce(o.name,'') AS organization_name, t.name AS team_name,
  coalesce(p.id,'') AS project_ref, coalesce(p.name,'') AS project_name,
  coalesce(u.name,w.name,'') AS owner_name,
  coalesce(creator.name,CASE k.created_by WHEN 'yaml' THEN 'YAML' WHEN 'admin' THEN 'Administrator' WHEN 'bootstrap_admin' THEN 'Administrator' WHEN 'system' THEN 'System' ELSE '' END) AS created_by_name
FROM gateway_managed_keys k
JOIN gateway_teams t ON t.id=k.team_id
LEFT JOIN gateway_organizations o ON o.id=t.organization_id
LEFT JOIN gateway_projects p ON p.team_id=t.id AND p.id=k.project_id
LEFT JOIN gateway_console_users u ON k.owner_kind='user' AND u.id=k.owner_id AND (u.organization_id IS NULL OR u.organization_id=t.organization_id)
LEFT JOIN gateway_workloads w ON k.owner_kind='workload' AND w.id=k.owner_id AND w.team_id=t.id
LEFT JOIN gateway_console_users creator ON creator.id=k.created_by AND (creator.organization_id IS NULL OR creator.organization_id=t.organization_id);

INSERT INTO gateway_schema_migrations(version) VALUES(465)`)
	return err
}
