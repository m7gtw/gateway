package store

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/m7gtw/gateway/internal/config"
)

// Artifacts (artifacts): pages agents publish over MCP. A page belongs to
// the console user its key acts as, and to the team and organization of
// that key; its content is kept here or, with an object store, under
// storage_key in a bucket only the gateway reads. Who may open a page is one
// SQL predicate (artifactReadable), applied before any count, page or
// search, so a page another organization owns is never seen, counted or
// found.

var (
	// ErrArtifactNotFound is a page that does not exist or that the reader
	// may not see: the two answer alike.
	ErrArtifactNotFound = errors.New("artifact not found")
	// ErrArtifactLimit is a new page past artifacts.max_per_user.
	ErrArtifactLimit = errors.New("artifact limit reached")
	// ErrArtifactIdempotency is an idempotency key already used for other
	// content.
	ErrArtifactIdempotency = errors.New("idempotency key already used for different content")
)

// migrateArtifacts (migration 452) adds the pages, their invitations, the
// idempotency keys of publishes and the object store's pending deletions,
// and lets gateway_policy_overrides hold the artifacts policy. The tables
// are new and empty; the CHECK swap on gateway_policy_overrides is NOT
// VALID because every stored name already satisfies the wider set.
func migrateArtifacts(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=452)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_policy_overrides DROP CONSTRAINT gateway_policy_overrides_name_check;
ALTER TABLE gateway_policy_overrides ADD CONSTRAINT gateway_policy_overrides_name_check CHECK(name IN('management_mcp','artifacts')) NOT VALID;
CREATE TABLE gateway_artifacts(
 id TEXT PRIMARY KEY CHECK(id ~ '^art_[0-9a-f]{24}$'),
 owner_user_id TEXT NOT NULL REFERENCES gateway_console_users(id),
 organization_id TEXT NOT NULL DEFAULT '' CHECK(char_length(organization_id)<=128),
 team_id TEXT NOT NULL DEFAULT '' CHECK(char_length(team_id)<=128),
 key_id TEXT NOT NULL DEFAULT '' CHECK(char_length(key_id)<=128),
 title TEXT NOT NULL CHECK(char_length(title) BETWEEN 1 AND 1000),
 format TEXT NOT NULL CHECK(format IN('html','markdown')),
 visibility TEXT NOT NULL CHECK(visibility IN('private','team','organization','public')),
 content TEXT,
 storage_key TEXT CHECK(storage_key IS NULL OR char_length(storage_key) BETWEEN 1 AND 512),
 content_sha256 TEXT NOT NULL CHECK(content_sha256 ~ '^[0-9a-f]{64}$'),
 size_bytes INTEGER NOT NULL CHECK(size_bytes>=0),
 public_token TEXT UNIQUE CHECK(public_token IS NULL OR public_token ~ '^[0-9a-f]{64}$'),
 public_views BIGINT NOT NULL DEFAULT 0,
 version INTEGER NOT NULL DEFAULT 1,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 CHECK((content IS NULL)<>(storage_key IS NULL)),
 CHECK((public_token IS NULL) OR visibility='public'));
CREATE INDEX gateway_artifacts_owner_idx ON gateway_artifacts(owner_user_id,updated_at DESC);
CREATE INDEX gateway_artifacts_organization_idx ON gateway_artifacts(organization_id,updated_at DESC);
CREATE TABLE gateway_artifact_invites(
 artifact_id TEXT NOT NULL REFERENCES gateway_artifacts(id) ON DELETE CASCADE,
 user_id TEXT NOT NULL REFERENCES gateway_console_users(id),
 PRIMARY KEY(artifact_id,user_id));
CREATE INDEX gateway_artifact_invites_user_idx ON gateway_artifact_invites(user_id,artifact_id);
CREATE TABLE gateway_artifact_publishes(
 owner_user_id TEXT NOT NULL,
 idempotency_key TEXT NOT NULL CHECK(char_length(idempotency_key) BETWEEN 1 AND 200),
 artifact_id TEXT NOT NULL REFERENCES gateway_artifacts(id) ON DELETE CASCADE,
 content_sha256 TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 PRIMARY KEY(owner_user_id,idempotency_key));
CREATE INDEX gateway_artifact_publishes_artifact_idx ON gateway_artifact_publishes(artifact_id);
CREATE TABLE gateway_artifact_pending_objects(
 storage_key TEXT PRIMARY KEY CHECK(char_length(storage_key) BETWEEN 1 AND 512),
 reason TEXT NOT NULL CHECK(reason IN('write','replace','delete')),
 attempts INTEGER NOT NULL DEFAULT 0,
 last_error TEXT NOT NULL DEFAULT '' CHECK(char_length(last_error)<=200),
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 updated_at TIMESTAMPTZ NOT NULL DEFAULT now());
INSERT INTO gateway_schema_migrations(version) VALUES(452)`)
	return e
}

// migrateArtifactStores (migration 454) records which object store holds a
// page's object and each pending object, so a storage change never deletes
// one store's objects from another and reports them instead; it indexes
// the idempotency keys by age, for their retention, and the pages by team,
// by age and by object, for listings and the sweep. The added columns are
// nullable or have a constant default, so no row is rewritten.
//
// migration-guard:index-lock the artifact tables are new in this same unreleased version (migration 452), so no released gateway holds rows in them when this step runs
func migrateArtifactStores(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=454)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_artifacts ADD COLUMN storage_store TEXT;
ALTER TABLE gateway_artifact_pending_objects ADD COLUMN store TEXT NOT NULL DEFAULT '';
CREATE INDEX gateway_artifact_publishes_created_idx ON gateway_artifact_publishes(created_at);
CREATE INDEX gateway_artifacts_team_idx ON gateway_artifacts(team_id,updated_at DESC);
CREATE INDEX gateway_artifacts_updated_idx ON gateway_artifacts(updated_at DESC);
CREATE INDEX gateway_artifacts_storage_key_idx ON gateway_artifacts(storage_key) WHERE storage_key IS NOT NULL;
INSERT INTO gateway_schema_migrations(version) VALUES(454)`)
	return e
}

// migrateArtifactObjectRecords (migration 455) records the size of each
// pending object, for the operator's list of objects waiting for deletion;
// a column for the epoch of each public link's policy, which revocation no
// longer reads (it follows the newest policy run, ReportArtifactLinkPolicy)
// and nothing writes; an index of pages by store, for the count of pages
// bound to another store and their adoption; and an index of replay claims
// by age, for their purge. The added columns are nullable without a
// default, so no row is rewritten: a pending object recorded before has no
// known size.
//
// migration-guard:index-lock gateway_artifacts and gateway_request_replay_claims are new in this same unreleased version (migrations 451 and 452), so no released gateway holds rows in them when this step runs
func migrateArtifactObjectRecords(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=455)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_artifact_pending_objects ADD COLUMN size_bytes INTEGER;
ALTER TABLE gateway_artifacts ADD COLUMN public_token_epoch TIMESTAMPTZ;
CREATE INDEX gateway_artifacts_storage_store_idx ON gateway_artifacts(storage_store) WHERE storage_key IS NOT NULL;
CREATE INDEX gateway_request_replay_claims_created_idx ON gateway_request_replay_claims(created_at);
INSERT INTO gateway_schema_migrations(version) VALUES(455)`)
	return e
}

// migrateArtifactLinkPolicies (migration 456) records the epoch of each
// policy that decides which public links stand, by the policy's ID, so a
// replica that restarts finds the epoch its policy already had instead of
// taking a new one (ReportArtifactLinkPolicy); and indexes the pending objects by
// age, for the operator's list. The table is new and empty.
//
// migration-guard:index-lock gateway_artifact_pending_objects is new in this same unreleased version (migration 452), so no released gateway holds rows in it when this step runs
func migrateArtifactLinkPolicies(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=456)`).Scan(&exists); e != nil || exists {
		return e
	}
	_, e := tx.Exec(ctx, `CREATE TABLE gateway_artifact_link_policies(
 policy TEXT PRIMARY KEY CHECK(policy ~ '^[0-9a-f]{64}$'),
 epoch TIMESTAMPTZ NOT NULL,
 seen_at TIMESTAMPTZ NOT NULL,
 alive_since TIMESTAMPTZ NOT NULL,
 CHECK(alive_since<=seen_at));
CREATE INDEX gateway_artifact_pending_objects_created_idx ON gateway_artifact_pending_objects(created_at,storage_key);
INSERT INTO gateway_schema_migrations(version) VALUES(456)`)
	return e
}

// artifactsPolicyName names the artifacts policy in gateway_policy_overrides.
const artifactsPolicyName = "artifacts"

// artifactsOverride reads the runtime policy of artifacts.
func artifactsOverride(ctx context.Context, tx pgx.Tx) (*config.ArtifactsPolicy, error) {
	return policyOverride(ctx, tx, artifactsPolicyName, func(p *config.ArtifactsPolicy) error { return p.Validate() })
}

// SetArtifactsPolicy stores (value) or removes (nil) the runtime policy of
// artifacts; see setPolicyOverride. A stored policy is the one every
// replica runs once it applies, so in the same transaction the public links
// it no longer allows are revoked (revokeArtifactPublicLinks) and it becomes
// the newest policy for public links: a replica that has not read it yet
// never revokes the links made under it.
//
// A removal changes neither: each replica goes back to the policy of its
// own YAML, which during a rolling deploy of the YAML is not the same on
// every replica, so the writer's YAML policy is not the deployment's.
// The YAML policies keep their epochs (ReportArtifactLinkPolicy; one a
// replica loaded after the stored policy was written takes a new one),
// the stored policy stops being reported, and five minutes after the last
// replica ran it the newest YAML policy still run revokes what it
// disallows.
func (s *Store) SetArtifactsPolicy(ctx context.Context, value *config.ArtifactsPolicy, expected int64, requestID string) (int64, bool, error) {
	var then func(pgx.Tx) error
	if value != nil {
		policy := *value
		then = func(tx pgx.Tx) error {
			if _, err := revokeArtifactPublicLinks(ctx, tx, policy, requestID); err != nil {
				return err
			}
			_, err := reportArtifactLinkPolicy(ctx, tx, policy.LinkPolicyID(), nil, true)
			return err
		}
	}
	return setPolicyOverrideThen(ctx, s, artifactsPolicyName, value, config.ArtifactsPolicy.Validate, expected, requestID, then)
}

// artifactLinkPolicyAlive is how long a policy is taken as still run by
// some replica after the last one reported it (each does every minute, in
// its background job); artifactLinkPolicyKept is how long a policy no
// replica runs keeps its record.
const (
	artifactLinkPolicyAlive = `interval '5 minutes'`
	artifactLinkPolicyKept  = `interval '30 days'`
)

// ReportArtifactLinkPolicy records that a replica runs policy, the policy
// that decides which public links stand (config.ArtifactsPolicy.LinkPolicyID),
// before the replica makes a link under it; the background job reports it
// with RevokeArtifactPublicLinks. loaded is how long ago the replica loaded
// the policy from its YAML (its start, or a change of its YAML), nil when
// the settings hold it.
//
// Each policy has an epoch, kept in the database: the database time it
// most recently became the deployed policy. Of the policies reported in
// the last five minutes, only the one with the newest epoch revokes links
// (RevokeArtifactPublicLinks); a replica on any other leaves them alone.
// A policy takes the database time as its epoch when
//
//   - it is first reported;
//   - a settings change stores it (SetArtifactsPolicy);
//   - a replica that loaded it after another policy with a later epoch was
//     deployed reports it while that one is still reported: a deploy that
//     goes back to it, which the replicas of the policy it leaves must no
//     longer overrule;
//   - it has been run for five minutes without a break, and no policy with
//     a later epoch has been reported in that time: the deploy that runs
//     it has finished.
//
// A replica that loaded its policy before the later one was deployed, as
// the replicas a rolling deploy is replacing did, keeps the earlier epoch,
// whenever it reports it. A replica that restarts on the earlier policy in
// the middle of that deploy loads it after the later one and is taken for
// a deploy that goes back: the two look alike to the database.
func (s *Store) ReportArtifactLinkPolicy(ctx context.Context, policy config.ArtifactsPolicy, loaded *time.Duration) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = reportArtifactLinkPolicy(ctx, tx, policy.LinkPolicyID(), loaded, false); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// reportArtifactLinkPolicy is ReportArtifactLinkPolicy in tx; forced makes
// the policy the newest whatever it was. It returns whether the policy is
// the newest of those reported in the last five minutes. One caller at a
// time, so two policies never get the same epoch, each reads the others'
// as committed, and replicas that load the same policy together give it
// one new epoch: the second finds it already newer than the policy it
// replaces.
func reportArtifactLinkPolicy(ctx context.Context, tx pgx.Tx, id string, loaded *time.Duration, forced bool) (bool, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('artifact-link-policies',0))`); err != nil {
		return false, err
	}
	var since *int64
	if loaded != nil {
		micros := max(loaded.Microseconds(), 0)
		since = &micros
	}
	var newest bool
	err := tx.QueryRow(ctx, `WITH t AS (SELECT clock_timestamp() AS at)
INSERT INTO gateway_artifact_link_policies AS p(policy,epoch,seen_at,alive_since) SELECT $1,at,at,at FROM t
ON CONFLICT(policy) DO UPDATE SET seen_at=EXCLUDED.seen_at,
 alive_since=CASE WHEN p.seen_at<EXCLUDED.seen_at-`+artifactLinkPolicyAlive+` THEN EXCLUDED.seen_at ELSE p.alive_since END,
 epoch=CASE WHEN $2::boolean
   OR ($3::bigint IS NOT NULL AND EXISTS(SELECT 1 FROM gateway_artifact_link_policies o WHERE o.epoch>p.epoch AND o.seen_at>=EXCLUDED.seen_at-`+artifactLinkPolicyAlive+`
     AND o.epoch<=EXCLUDED.seen_at-$3::bigint*interval '1 microsecond'))
   OR (p.seen_at>=EXCLUDED.seen_at-`+artifactLinkPolicyAlive+` AND p.alive_since<=EXCLUDED.seen_at-`+artifactLinkPolicyAlive+`
   AND EXISTS(SELECT 1 FROM gateway_artifact_link_policies o WHERE o.epoch>p.epoch)
   AND NOT EXISTS(SELECT 1 FROM gateway_artifact_link_policies o WHERE o.epoch>p.epoch AND o.seen_at>=EXCLUDED.seen_at-`+artifactLinkPolicyAlive+`))
  THEN EXCLUDED.seen_at ELSE p.epoch END
RETURNING NOT EXISTS(SELECT 1 FROM gateway_artifact_link_policies o WHERE o.policy<>p.policy AND o.epoch>p.epoch AND o.seen_at>=p.seen_at-`+artifactLinkPolicyAlive+`)`, id, forced, since).Scan(&newest)
	if err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, `DELETE FROM gateway_artifact_link_policies WHERE seen_at<now()-`+artifactLinkPolicyKept)
	return newest, err
}

// Artifact is one page's record. Content is filled only by ArtifactContent.
type Artifact struct {
	ID             string `json:"id"`
	OwnerUserID    string `json:"owner_user_id"`
	OwnerName      string `json:"owner_name"`
	OrganizationID string `json:"organization_id"`
	TeamID         string `json:"team_id"`
	KeyID          string `json:"-"`
	Title          string `json:"title"`
	Format         string `json:"format"`
	Visibility     string `json:"visibility"`
	ContentSHA256  string `json:"content_sha256"`
	SizeBytes      int    `json:"size_bytes"`
	StorageKey     string `json:"-"`
	// StorageStore names the object store that holds StorageKey (see
	// ArtifactObject); "" for content in the database, or an object written
	// before stores were recorded.
	StorageStore string   `json:"-"`
	PublicToken  string   `json:"-"`
	PublicViews  int64    `json:"public_views"`
	Invites      []string `json:"invites"`
	// InviteeNames are the invitees' names, in the order of Invites.
	InviteeNames []string  `json:"-"`
	Version      int       `json:"version"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	Content      string    `json:"-"`
}

// Audience is the widest group the page reaches: public, organization,
// team, users (invited people on a private page) or none.
func (a Artifact) Audience() string {
	switch a.Visibility {
	case "public":
		return config.ArtifactAudiencePublic
	case "organization":
		return config.ArtifactAudienceOrganization
	case "team":
		return config.ArtifactAudienceTeam
	}
	if len(a.Invites) > 0 {
		return config.ArtifactAudienceUsers
	}
	return config.ArtifactAudienceNone
}

// SignedInAudience is the audience the page reaches in the console: a
// public page reaches its organization there, and the public only through
// its link, which its caller checks against the caps on its own.
func (a Artifact) SignedInAudience() string {
	if a.Visibility == "public" {
		return config.ArtifactAudienceOrganization
	}
	return a.Audience()
}

// ArtifactReader is who reads: a console user, with the pages they manage
// (artifacts:manage: every page, or the pages of one organization), and the
// audience caps in force, which close a page whose audience exceeds them to
// everyone but its owner and its managers.
type ArtifactReader struct {
	UserID             string
	ManageAll          bool
	ManageOrganization string
	Policy             config.ArtifactsPolicy
}

// artifactInviteeSQL is the SQL of "invitation ai counts": its invitee
// belongs to the page's organization now. An invitee moved to another
// organization, by any path, no longer reaches the page, is not counted in
// its audience and is not listed among its invitees.
const artifactInviteeSQL = `EXISTS(SELECT 1 FROM gateway_console_users iu WHERE iu.id=ai.user_id AND COALESCE(iu.organization_id,'')=a.organization_id)`

// artifactAudienceSQL ranks a page's signed-in audience (SignedInAudience)
// as config.ArtifactAudienceRank does.
const artifactAudienceSQL = `(CASE a.visibility WHEN 'public' THEN 3 WHEN 'organization' THEN 3 WHEN 'team' THEN 2 ELSE (CASE WHEN EXISTS(SELECT 1 FROM gateway_artifact_invites ai WHERE ai.artifact_id=a.id AND ` + artifactInviteeSQL + `) THEN 1 ELSE 0 END) END)`

// manages is the SQL of "the reader manages page a", with its arguments
// appended to args.
func (r ArtifactReader) manages(args *[]any) string {
	*args = append(*args, r.ManageAll, r.ManageOrganization)
	return `($` + strconv.Itoa(len(*args)-1) + `::bool OR ($` + strconv.Itoa(len(*args)) + `::text<>'' AND a.organization_id=$` + strconv.Itoa(len(*args)) + `))`
}

// artifactCapSQL is the SQL rank of the widest audience page a may have
// under the policy (config.ArtifactsPolicy.Cap), with its arguments
// appended to args.
func artifactCapSQL(p config.ArtifactsPolicy, args *[]any) string {
	orgIDs, orgRanks, teamIDs, teamRanks := []string{}, []int{}, []string{}, []int{}
	for id, audience := range p.AudienceCaps.Organizations {
		orgIDs, orgRanks = append(orgIDs, id), append(orgRanks, config.ArtifactAudienceRank(audience))
	}
	for id, audience := range p.AudienceCaps.Teams {
		teamIDs, teamRanks = append(teamIDs, id), append(teamRanks, config.ArtifactAudienceRank(audience))
	}
	widest := config.ArtifactAudienceRank(p.MaxAudience)
	if !p.PublicLinks {
		widest = min(widest, config.ArtifactAudienceRank(config.ArtifactAudienceOrganization))
	}
	*args = append(*args, widest, orgIDs, orgRanks, teamIDs, teamRanks)
	n := len(*args)
	return `LEAST($` + strconv.Itoa(n-4) + `::int,COALESCE((SELECT c.r FROM unnest($` + strconv.Itoa(n-3) + `::text[],$` + strconv.Itoa(n-2) + `::int[]) AS c(id,r) WHERE c.id=a.organization_id AND a.organization_id<>''),4),COALESCE((SELECT c.r FROM unnest($` + strconv.Itoa(n-1) + `::text[],$` + strconv.Itoa(n) + `::int[]) AS c(id,r) WHERE c.id=a.team_id AND a.team_id<>''),4))`
}

// readable is the SQL predicate of "the reader may open page a": its owner
// and its managers always; anyone else only while the page's audience is
// within its cap, and then an invited user of the page's organization, a
// member of its team (team), or a user of its organization (organization,
// public).
func (r ArtifactReader) readable(args *[]any) string {
	*args = append(*args, r.UserID)
	user := `$` + strconv.Itoa(len(*args))
	manages := r.manages(args)
	cap := artifactCapSQL(r.Policy, args)
	return `(a.owner_user_id=` + user + ` OR ` + manages + ` OR (` + artifactAudienceSQL + `<=` + cap + ` AND (EXISTS(SELECT 1 FROM gateway_artifact_invites ai WHERE ai.artifact_id=a.id AND ai.user_id=` + user + ` AND ` + artifactInviteeSQL + `)
 OR (a.visibility='team' AND EXISTS(SELECT 1 FROM gateway_effective_user_teams m WHERE m.user_id=` + user + ` AND m.team_id=a.team_id))
 OR (a.visibility IN('organization','public') AND a.organization_id=(SELECT COALESCE(u.organization_id,'') FROM gateway_console_users u WHERE u.id=` + user + `)))))`
}

const artifactColumns = `a.id,a.owner_user_id,COALESCE(u.name,''),a.organization_id,a.team_id,a.key_id,a.title,a.format,a.visibility,a.content_sha256,a.size_bytes,COALESCE(a.storage_key,''),COALESCE(a.storage_store,''),COALESCE(a.public_token,''),a.public_views,
 COALESCE((SELECT array_agg(ai.user_id ORDER BY ai.user_id) FROM gateway_artifact_invites ai WHERE ai.artifact_id=a.id AND ` + artifactInviteeSQL + `),'{}'),
 COALESCE((SELECT array_agg((SELECT COALESCE(n.name,'') FROM gateway_console_users n WHERE n.id=ai.user_id) ORDER BY ai.user_id) FROM gateway_artifact_invites ai WHERE ai.artifact_id=a.id AND ` + artifactInviteeSQL + `),'{}'),a.version,a.created_at,a.updated_at`

func scanArtifact(row pgx.Row, extra ...any) (Artifact, error) {
	var a Artifact
	err := row.Scan(append([]any{&a.ID, &a.OwnerUserID, &a.OwnerName, &a.OrganizationID, &a.TeamID, &a.KeyID, &a.Title, &a.Format, &a.Visibility, &a.ContentSHA256, &a.SizeBytes, &a.StorageKey, &a.StorageStore, &a.PublicToken, &a.PublicViews, &a.Invites, &a.InviteeNames, &a.Version, &a.CreatedAt, &a.UpdatedAt}, extra...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Artifact{}, ErrArtifactNotFound
	}
	return a, err
}

// Artifact reads one page the reader may open; one it may not, or none,
// is ErrArtifactNotFound.
func (s *Store) Artifact(ctx context.Context, reader ArtifactReader, id string) (Artifact, error) {
	args := []any{id}
	return scanArtifact(s.pool.QueryRow(ctx, `SELECT `+artifactColumns+` FROM gateway_artifacts a LEFT JOIN gateway_console_users u ON u.id=a.owner_user_id WHERE a.id=$1 AND `+reader.readable(&args), args...))
}

// ArtifactContent reads one page the reader may open with its content, or
// its storage key when the content is in the object store.
func (s *Store) ArtifactContent(ctx context.Context, reader ArtifactReader, id string) (Artifact, error) {
	args := []any{id}
	var content *string
	a, err := scanArtifact(s.pool.QueryRow(ctx, `SELECT `+artifactColumns+`,a.content FROM gateway_artifacts a LEFT JOIN gateway_console_users u ON u.id=a.owner_user_id WHERE a.id=$1 AND `+reader.readable(&args), args...), &content)
	if content != nil {
		a.Content = *content
	}
	return a, err
}

// PublicArtifact reads the page of a public link: one that is public now,
// with its content. Whether its caps still allow the public is the
// caller's check; a link that is not (or no longer) public is
// ErrArtifactNotFound.
func (s *Store) PublicArtifact(ctx context.Context, token string) (Artifact, error) {
	var content *string
	a, err := scanArtifact(s.pool.QueryRow(ctx, `SELECT `+artifactColumns+`,a.content FROM gateway_artifacts a LEFT JOIN gateway_console_users u ON u.id=a.owner_user_id WHERE a.public_token=$1 AND a.visibility='public'`, token), &content)
	if err == nil && content != nil {
		a.Content = *content
	}
	return a, err
}

// CountPublicArtifactView counts one view of a public page.
func (s *Store) CountPublicArtifactView(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE gateway_artifacts SET public_views=public_views+1 WHERE id=$1`, id)
	return err
}

// ArtifactQuery lists pages: view mine (the reader's own), shared (others'
// the reader may open) or managed (every page the reader manages); search
// matches the title, case folded; Before, when set, starts after that page
// in the listing's order.
type ArtifactQuery struct {
	View   string
	Search string
	Limit  int
	Before *ArtifactCursor
}

// ArtifactCursor is a page's place in a listing: newest first, then by ID.
type ArtifactCursor struct {
	UpdatedAt time.Time
	ID        string
}

// ListArtifacts lists the pages the query names that the reader may open,
// newest first.
func (s *Store) ListArtifacts(ctx context.Context, reader ArtifactReader, q ArtifactQuery) ([]Artifact, error) {
	query, args := listArtifactsSQL(reader, q)
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Artifact{}
	for rows.Next() {
		a, err := scanArtifact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// listArtifactsSQL is the query of ListArtifacts. The pages a reader may
// open are gathered first by one index-backed branch per way in: the pages
// it owns, is invited to, or reaches by team, organization or management;
// so a listing reads the
// reader's pages and never every organization's; readable then decides on
// each, as for one page. Only a manager of every page reads them all.
func listArtifactsSQL(reader ArtifactReader, q ArtifactQuery) (string, []any) {
	args := []any{}
	where := reader.readable(&args)
	// A parameter is added only when a branch uses it: PostgreSQL refuses
	// one it cannot type.
	user, organization := "", ""
	param := func(slot *string, v any) string {
		if *slot == "" {
			args = append(args, v)
			*slot = `$` + strconv.Itoa(len(args)) + `::text`
		}
		return *slot
	}
	owned := func() string {
		return `SELECT o.id FROM gateway_artifacts o WHERE o.owner_user_id=` + param(&user, reader.UserID)
	}
	shared := func() []string {
		u := param(&user, reader.UserID)
		return []string{
			`SELECT ai.artifact_id FROM gateway_artifact_invites ai WHERE ai.user_id=` + u,
			`SELECT t.id FROM gateway_artifacts t WHERE t.visibility='team' AND t.team_id=ANY(ARRAY(SELECT m.team_id FROM gateway_effective_user_teams m WHERE m.user_id=` + u + `))`,
			`SELECT g.id FROM gateway_artifacts g WHERE g.visibility IN('organization','public') AND g.organization_id=(SELECT COALESCE(u.organization_id,'') FROM gateway_console_users u WHERE u.id=` + u + `)`,
		}
	}
	managed := func() []string {
		if reader.ManageOrganization == "" {
			return nil
		}
		return []string{`SELECT m.id FROM gateway_artifacts m WHERE m.organization_id=` + param(&organization, reader.ManageOrganization)}
	}
	switch q.View {
	case "mine":
		args = append(args, reader.UserID)
		where += ` AND a.owner_user_id=$` + strconv.Itoa(len(args))
	case "shared":
		args = append(args, reader.UserID)
		where += ` AND a.owner_user_id<>$` + strconv.Itoa(len(args))
	case "managed":
		where += ` AND ` + reader.manages(&args)
	}
	from := `gateway_artifacts a`
	if !reader.ManageAll {
		var branches []string
		switch q.View {
		case "mine":
			branches = []string{owned()}
		case "shared":
			branches = append(shared(), managed()...)
		case "managed":
			branches = managed()
		default:
			branches = append(append([]string{owned()}, shared()...), managed()...)
		}
		if len(branches) == 0 {
			branches = []string{`SELECT NULL::text WHERE false`}
		}
		from = `(` + strings.Join(branches, ` UNION `) + `) c(id) JOIN gateway_artifacts a ON a.id=c.id`
	}
	if q.Search != "" {
		args = append(args, "%"+likeEscape(strings.ToLower(q.Search))+"%")
		where += ` AND lower(a.title) LIKE $` + strconv.Itoa(len(args)) + ` ESCAPE '\'`
	}
	if q.Before != nil {
		args = append(args, q.Before.UpdatedAt, q.Before.ID)
		where += ` AND (a.updated_at,a.id)<($` + strconv.Itoa(len(args)-1) + `::timestamptz,$` + strconv.Itoa(len(args)) + `::text)`
	}
	args = append(args, max(1, q.Limit))
	return `SELECT ` + artifactColumns + ` FROM ` + from + ` LEFT JOIN gateway_console_users u ON u.id=a.owner_user_id WHERE ` + where + ` ORDER BY a.updated_at DESC,a.id DESC LIMIT $` + strconv.Itoa(len(args)), args
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// ArtifactPublish is one publish: a new page (ID empty, or an ID the store
// has not seen, chosen by the caller so the object store can name the
// content first) or an update of the owner's page in place.
type ArtifactPublish struct {
	ID, OwnerUserID, KeyID, TeamID, OrganizationID string
	Update                                         bool
	Title, Format                                  string
	// Content is the page in the database; StorageKey names it in the
	// object store StorageStore instead.
	Content, StorageKey, StorageStore string
	SHA256                            string
	Size                              int
	IdempotencyKey                    string
	MaxPerUser                        int
	RequestID                         string
}

// ArtifactDecision checks a share (or a publish that shares) inside its
// transaction: before is the page as it was locked (zero for a new page),
// after the page as it will be, with the invitees it will have; an error
// refuses it.
type ArtifactDecision func(before, after Artifact) error

// ArtifactObject is an object of an object store: its name, the store that
// holds it (the fingerprint of the bucket's configuration that wrote it)
// and its size in bytes. An object of a store the gateway no longer
// configures is never deleted from another one: it is reported as
// orphaned. Store "" is an object recorded before stores were (migration
// 454): it counts as the store configured now.
type ArtifactObject struct {
	Key, Store string
	Size       int
}

// artifactIdempotencyWindow is how long a publish's idempotency key holds:
// a retry within it returns the page the key made; past it the key is
// forgotten (ExpireArtifactPublishes) and makes a new page.
const artifactIdempotencyWindow = `interval '24 hours'`

// notePendingObject records an object as pending deletion (or, for a
// write, pending its page), with the store that holds it.
func notePendingObject(ctx context.Context, tx pgx.Tx, o ArtifactObject, reason string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_artifact_pending_objects(storage_key,reason,store,size_bytes) VALUES($1,$2,$3,$4) ON CONFLICT(storage_key) DO UPDATE SET reason=EXCLUDED.reason,store=EXCLUDED.store,size_bytes=EXCLUDED.size_bytes,updated_at=now()`, o.Key, reason, o.Store, o.Size)
	return err
}

// ArtifactSharing is what a publish or a share sets: nil keeps it.
type ArtifactSharing struct {
	Visibility *string
	// Invitees replaces the invited users.
	Invitees []string
	// PublicToken is the new link's token when the page becomes public.
	PublicToken string
}

// PublishArtifact stores a page, or updates the owner's page in place,
// under the owner's lock. A retry with the same idempotency key and the
// same content returns the page it made (reused); other content under the
// key is ErrArtifactIdempotency. A new page past max_per_user is
// ErrArtifactLimit. An update of a page the owner does not own is
// ErrArtifactNotFound. replaced is the object the update left (Key ""
// for none), to be deleted from its object store once committed; it is
// recorded as pending in the same transaction.
func (s *Store) PublishArtifact(ctx context.Context, in ArtifactPublish, sharing ArtifactSharing, decide ArtifactDecision) (a Artifact, reused bool, replaced ArtifactObject, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Artifact{}, false, ArtifactObject{}, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('artifact-owner:'||$1::text,0))`, in.OwnerUserID); err != nil {
		return Artifact{}, false, ArtifactObject{}, err
	}
	if in.IdempotencyKey != "" {
		var id, sum string
		switch err = tx.QueryRow(ctx, `SELECT artifact_id,content_sha256 FROM gateway_artifact_publishes WHERE owner_user_id=$1 AND idempotency_key=$2 AND created_at>now()-`+artifactIdempotencyWindow, in.OwnerUserID, in.IdempotencyKey).Scan(&id, &sum); {
		case err == nil && sum != in.SHA256:
			return Artifact{}, false, ArtifactObject{}, ErrArtifactIdempotency
		case err == nil:
			a, err = scanArtifact(tx.QueryRow(ctx, `SELECT `+artifactColumns+` FROM gateway_artifacts a LEFT JOIN gateway_console_users u ON u.id=a.owner_user_id WHERE a.id=$1`, id))
			if err != nil {
				return Artifact{}, false, ArtifactObject{}, err
			}
			// The pending write of a retry's own object is not needed: the
			// first publish stored the same content.
			if in.StorageKey != "" && in.StorageKey != a.StorageKey {
				replaced = ArtifactObject{Key: in.StorageKey, Store: in.StorageStore, Size: in.Size}
				if err = notePendingObject(ctx, tx, replaced, "replace"); err != nil {
					return Artifact{}, false, ArtifactObject{}, err
				}
			}
			return a, true, replaced, tx.Commit(ctx)
		case !errors.Is(err, pgx.ErrNoRows):
			return Artifact{}, false, ArtifactObject{}, err
		}
	}
	var content, key, store *string
	if in.StorageKey != "" {
		key, store = &in.StorageKey, &in.StorageStore
	} else {
		content = &in.Content
	}
	action := "artifacts.publish"
	var stored Artifact
	if in.Update {
		action = "artifacts.update"
		stored, err = scanArtifact(tx.QueryRow(ctx, `SELECT `+artifactColumns+` FROM gateway_artifacts a LEFT JOIN gateway_console_users u ON u.id=a.owner_user_id WHERE a.id=$1 AND a.owner_user_id=$2 FOR UPDATE OF a`, in.ID, in.OwnerUserID))
		if err != nil {
			return Artifact{}, false, ArtifactObject{}, err
		}
		if stored.StorageKey != "" && stored.StorageKey != in.StorageKey {
			replaced = ArtifactObject{Key: stored.StorageKey, Store: stored.StorageStore, Size: stored.SizeBytes}
		}
		if _, err = tx.Exec(ctx, `UPDATE gateway_artifacts SET title=$2,format=$3,content=$4,storage_key=$5,storage_store=$6,content_sha256=$7,size_bytes=$8,key_id=$9,version=version+1,updated_at=now() WHERE id=$1`,
			in.ID, in.Title, in.Format, content, key, store, in.SHA256, in.Size, in.KeyID); err != nil {
			return Artifact{}, false, ArtifactObject{}, err
		}
	} else {
		var owned int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM gateway_artifacts WHERE owner_user_id=$1`, in.OwnerUserID).Scan(&owned); err != nil {
			return Artifact{}, false, ArtifactObject{}, err
		}
		if owned >= in.MaxPerUser {
			return Artifact{}, false, ArtifactObject{}, ErrArtifactLimit
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_artifacts(id,owner_user_id,organization_id,team_id,key_id,title,format,visibility,content,storage_key,storage_store,content_sha256,size_bytes) VALUES($1,$2,$3,$4,$5,$6,$7,'private',$8,$9,$10,$11,$12)`,
			in.ID, in.OwnerUserID, in.OrganizationID, in.TeamID, in.KeyID, in.Title, in.Format, content, key, store, in.SHA256, in.Size); err != nil {
			return Artifact{}, false, ArtifactObject{}, err
		}
	}
	if err = applyArtifactSharing(ctx, tx, in.ID, stored, sharing, decide); err != nil {
		return Artifact{}, false, ArtifactObject{}, err
	}
	if in.IdempotencyKey != "" {
		// A key past its window may still have its row until the sweep: the
		// new publish takes it over.
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_artifact_publishes(owner_user_id,idempotency_key,artifact_id,content_sha256) VALUES($1,$2,$3,$4)
 ON CONFLICT(owner_user_id,idempotency_key) DO UPDATE SET artifact_id=EXCLUDED.artifact_id,content_sha256=EXCLUDED.content_sha256,created_at=now()`, in.OwnerUserID, in.IdempotencyKey, in.ID, in.SHA256); err != nil {
			return Artifact{}, false, ArtifactObject{}, err
		}
	}
	// The new object is now referenced: no longer a pending write. The one
	// it replaced is pending until it is deleted.
	if in.StorageKey != "" {
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_artifact_pending_objects WHERE storage_key=$1`, in.StorageKey); err != nil {
			return Artifact{}, false, ArtifactObject{}, err
		}
	}
	if replaced.Key != "" {
		if err = notePendingObject(ctx, tx, replaced, "replace"); err != nil {
			return Artifact{}, false, ArtifactObject{}, err
		}
	}
	if a, err = scanArtifact(tx.QueryRow(ctx, `SELECT `+artifactColumns+` FROM gateway_artifacts a LEFT JOIN gateway_console_users u ON u.id=a.owner_user_id WHERE a.id=$1`, in.ID)); err != nil {
		return Artifact{}, false, ArtifactObject{}, err
	}
	if err = auditArtifact(ctx, tx, action, a, in.RequestID); err != nil {
		return Artifact{}, false, ArtifactObject{}, err
	}
	return a, false, replaced, tx.Commit(ctx)
}

// applyArtifactSharing sets what sharing names on a locked page, after the
// decision accepts the page as it will be (before is the page as it was
// locked).
func applyArtifactSharing(ctx context.Context, tx pgx.Tx, id string, before Artifact, sharing ArtifactSharing, decide ArtifactDecision) error {
	if sharing.Invitees != nil {
		if _, err := tx.Exec(ctx, `DELETE FROM gateway_artifact_invites WHERE artifact_id=$1 AND NOT(user_id=ANY($2::text[]))`, id, sharing.Invitees); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO gateway_artifact_invites(artifact_id,user_id) SELECT $1::text,unnest($2::text[]) ON CONFLICT DO NOTHING`, id, sharing.Invitees); err != nil {
			return err
		}
	}
	if sharing.Visibility != nil {
		// A page that stays public keeps its link; one that becomes public
		// gets the new one; any other visibility drops it.
		if _, err := tx.Exec(ctx, `UPDATE gateway_artifacts SET visibility=$2::text,
 public_token=CASE WHEN $2::text<>'public' THEN NULL WHEN visibility='public' AND public_token IS NOT NULL THEN public_token ELSE NULLIF($3::text,'') END WHERE id=$1`, id, *sharing.Visibility, sharing.PublicToken); err != nil {
			return err
		}
	}
	if decide == nil {
		return nil
	}
	a, err := scanArtifact(tx.QueryRow(ctx, `SELECT `+artifactColumns+` FROM gateway_artifacts a LEFT JOIN gateway_console_users u ON u.id=a.owner_user_id WHERE a.id=$1`, id))
	if err != nil {
		return err
	}
	return decide(before, a)
}

func auditArtifact(ctx context.Context, tx pgx.Tx, action string, a Artifact, requestID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version,organization_id) VALUES($1,$2,$3,$4,$5,NULLIF($6::text,''))`, action, a.ID, auditActor(ctx), requestID, a.Version, a.OrganizationID)
	return err
}

// ShareArtifact changes who a page reaches, for its owner or a manager
// (reader): the page is locked, the change applied, and decide accepts the
// page as it will be or refuses the whole change. A page the reader may
// not change is ErrArtifactNotFound. A change that leaves the page as it
// was writes nothing and no audit row.
func (s *Store) ShareArtifact(ctx context.Context, reader ArtifactReader, id string, sharing ArtifactSharing, decide ArtifactDecision, requestID string) (Artifact, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Artifact{}, false, err
	}
	defer tx.Rollback(ctx)
	args := []any{id, reader.UserID}
	before, err := scanArtifact(tx.QueryRow(ctx, `SELECT `+artifactColumns+` FROM gateway_artifacts a LEFT JOIN gateway_console_users u ON u.id=a.owner_user_id WHERE a.id=$1 AND (a.owner_user_id=$2 OR `+reader.manages(&args)+`) FOR UPDATE OF a`, args...))
	if err != nil {
		return Artifact{}, false, err
	}
	if err = applyArtifactSharing(ctx, tx, id, before, sharing, decide); err != nil {
		return Artifact{}, false, err
	}
	after, err := scanArtifact(tx.QueryRow(ctx, `SELECT `+artifactColumns+` FROM gateway_artifacts a LEFT JOIN gateway_console_users u ON u.id=a.owner_user_id WHERE a.id=$1`, id))
	if err != nil {
		return Artifact{}, false, err
	}
	if after.Visibility == before.Visibility && after.PublicToken == before.PublicToken && strings.Join(after.Invites, ",") == strings.Join(before.Invites, ",") {
		return after, false, nil
	}
	if err = tx.QueryRow(ctx, `UPDATE gateway_artifacts SET version=version+1,updated_at=now() WHERE id=$1 RETURNING version,updated_at`, id).Scan(&after.Version, &after.UpdatedAt); err != nil {
		return Artifact{}, false, err
	}
	if err = auditArtifact(ctx, tx, "artifacts.share", after, requestID); err != nil {
		return Artifact{}, false, err
	}
	return after, true, tx.Commit(ctx)
}

// DeleteArtifact deletes a page for its owner or a manager (reader), with
// its invitations and idempotency keys, and records its object (if any) as
// pending deletion in the same transaction; the caller deletes the object
// and then the pending row. A page the reader may not delete is
// ErrArtifactNotFound.
func (s *Store) DeleteArtifact(ctx context.Context, reader ArtifactReader, id, requestID string) (Artifact, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Artifact{}, err
	}
	defer tx.Rollback(ctx)
	args := []any{id, reader.UserID}
	a, err := scanArtifact(tx.QueryRow(ctx, `SELECT `+artifactColumns+` FROM gateway_artifacts a LEFT JOIN gateway_console_users u ON u.id=a.owner_user_id WHERE a.id=$1 AND (a.owner_user_id=$2 OR `+reader.manages(&args)+`) FOR UPDATE OF a`, args...))
	if err != nil {
		return Artifact{}, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM gateway_artifacts WHERE id=$1`, id); err != nil {
		return Artifact{}, err
	}
	if a.StorageKey != "" {
		if err = notePendingObject(ctx, tx, ArtifactObject{Key: a.StorageKey, Store: a.StorageStore, Size: a.SizeBytes}, "delete"); err != nil {
			return Artifact{}, err
		}
	}
	if err = auditArtifact(ctx, tx, "artifacts.delete", a, requestID); err != nil {
		return Artifact{}, err
	}
	return a, tx.Commit(ctx)
}

// ArtifactInvitees resolves console users of an organization by ID or by
// name (a console user's name is usually their e-mail), case folded: each
// reference must name exactly one active user of the organization, or the
// reference is returned as unknown. Users of other organizations and
// disabled users are unknown alike.
func (s *Store) ArtifactInvitees(ctx context.Context, organization string, refs []string) (ids []string, unknown string, err error) {
	seen := map[string]bool{}
	for _, ref := range refs {
		var matched []string
		rows, err := s.pool.Query(ctx, `SELECT u.id FROM gateway_console_users u WHERE u.disabled_at IS NULL AND COALESCE(u.organization_id,'')=$1 AND (u.id=$2 OR lower(u.name)=lower($2)
 OR EXISTS(SELECT 1 FROM gateway_federated_identities f WHERE f.user_id=u.id AND f.email<>'' AND lower(f.email)=lower($2))) LIMIT 2`, organization, ref)
		if err != nil {
			return nil, "", err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, "", err
			}
			matched = append(matched, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, "", err
		}
		if len(matched) != 1 {
			return nil, ref, nil
		}
		if !seen[matched[0]] {
			seen[matched[0]] = true
			ids = append(ids, matched[0])
		}
	}
	return ids, "", nil
}

// PendingArtifactObject is an object the store does not reference (a write
// whose page was never committed, the content an update replaced, a deleted
// page's content), still to be deleted from the object store that holds it.
// SizeBytes is nil for an object recorded before sizes were (migration
// 455). Settled is false for a write recorded less than five minutes ago,
// whose publish may still commit and reference it.
type PendingArtifactObject struct {
	StorageKey string
	Store      string
	SizeBytes  *int64
	Reason     string
	Attempts   int
	LastError  string
	CreatedAt  time.Time
	Settled    bool
}

const pendingObjectColumns = `storage_key,store,size_bytes,reason,attempts,last_error,created_at,(reason<>'write' OR updated_at<=now()-interval '5 minutes')`

func scanPendingObject(row pgx.Row) (PendingArtifactObject, error) {
	var p PendingArtifactObject
	err := row.Scan(&p.StorageKey, &p.Store, &p.SizeBytes, &p.Reason, &p.Attempts, &p.LastError, &p.CreatedAt, &p.Settled)
	return p, err
}

// NoteArtifactObjectWrite records an object about to be written, before it
// is: if the page is never committed, the object is found and deleted.
func (s *Store) NoteArtifactObjectWrite(ctx context.Context, o ArtifactObject) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_artifact_pending_objects(storage_key,reason,store,size_bytes) VALUES($1,'write',$2,$3) ON CONFLICT(storage_key) DO NOTHING`, o.Key, o.Store, o.Size)
	return err
}

// pendingInStoreSQL is the SQL of "pending object o is of the store $n
// configured now": its own store, or none recorded (before migration 454).
func pendingInStoreSQL(n int) string {
	p := `$` + strconv.Itoa(n)
	return `(` + p + `::text<>'' AND (store=` + p + `::text OR store=''))`
}

// ArtifactObjectReferenced reports whether a page holds the object.
func (s *Store) ArtifactObjectReferenced(ctx context.Context, key string) (bool, error) {
	var held bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_artifacts WHERE storage_key=$1)`, key).Scan(&held)
	return held, err
}

// PendingArtifactObjects lists the pending objects of the object store
// store older than the given age, oldest first, at most limit. Another
// store's objects are never listed: this gateway cannot reach them.
func (s *Store) PendingArtifactObjects(ctx context.Context, store string, olderThan time.Duration, limit int) ([]PendingArtifactObject, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+pendingObjectColumns+` FROM gateway_artifact_pending_objects WHERE `+pendingInStoreSQL(1)+` AND updated_at<=now()-make_interval(secs=>$2) ORDER BY updated_at,storage_key LIMIT $3`, store, olderThan.Seconds(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PendingArtifactObject{}
	for rows.Next() {
		p, err := scanPendingObject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// artifactObjectListSQL reads one page of the list in the order of
// gateway_artifact_pending_objects_created_idx, from the cursor on.
const artifactObjectListSQL = `SELECT ` + pendingObjectColumns + ` FROM gateway_artifact_pending_objects WHERE (created_at,storage_key)>($1,$2) ORDER BY created_at,storage_key LIMIT $3`

// ArtifactObjectList lists, oldest first, the pending objects of every
// store, at most limit, after the cursor (the last one's since and name);
// the operator's view of what is waiting for deletion and what is
// orphaned.
func (s *Store) ArtifactObjectList(ctx context.Context, afterTime time.Time, afterName string, limit int) ([]PendingArtifactObject, error) {
	rows, err := s.pool.Query(ctx, artifactObjectListSQL, afterTime, afterName, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PendingArtifactObject{}
	for rows.Next() {
		p, err := scanPendingObject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ArtifactStoreCount is another store's share of the records: the pages
// whose object it holds and the pending objects recorded in it.
type ArtifactStoreCount struct {
	Store   string `json:"store"`
	Pages   int64  `json:"pages"`
	Objects int64  `json:"objects"`
}

// ArtifactOtherStores lists the stores other than current ("" for none)
// that pages or pending objects are recorded in, at most 100, by ID: the
// stores an operator may adopt.
func (s *Store) ArtifactOtherStores(ctx context.Context, current string) ([]ArtifactStoreCount, error) {
	rows, err := s.pool.Query(ctx, `SELECT store,sum(pages)::bigint,sum(objects)::bigint FROM(
 SELECT storage_store AS store,count(*) AS pages,0 AS objects FROM gateway_artifacts WHERE `+otherStorePagesSQL+` GROUP BY storage_store
 UNION ALL SELECT store,0,count(*) FROM gateway_artifact_pending_objects WHERE store NOT IN('',$1::text) GROUP BY store) c GROUP BY store ORDER BY store LIMIT 100`, current)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (ArtifactStoreCount, error) {
		var c ArtifactStoreCount
		err := row.Scan(&c.Store, &c.Pages, &c.Objects)
		return c, err
	})
}

// PendingArtifactObjectByName reads one pending object; ok is false for
// none.
func (s *Store) PendingArtifactObjectByName(ctx context.Context, name string) (PendingArtifactObject, bool, error) {
	p, err := scanPendingObject(s.pool.QueryRow(ctx, `SELECT `+pendingObjectColumns+` FROM gateway_artifact_pending_objects WHERE storage_key=$1`, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return p, false, nil
	}
	return p, err == nil, err
}

// ResolveArtifactObjectBy drops a pending object an operator deleted from
// its store, or only forgot because a page holds it, and writes the audit
// row (action) in the same statement: neither is stored without the other,
// so a retry after a failure finds the record and leaves exactly one audit
// row, and a second call, which finds none, writes nothing. It reports
// whether the record was there.
func (s *Store) ResolveArtifactObjectBy(ctx context.Context, key, action, requestID string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `WITH gone AS (DELETE FROM gateway_artifact_pending_objects WHERE storage_key=$1 RETURNING storage_key)
INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) SELECT $2,storage_key,$3,$4,0 FROM gone`, key, action, auditActor(ctx), requestID)
	return tag.RowsAffected() == 1, err
}

// artifactAdoptBatch bounds the rows one transaction of AdoptArtifactObjects
// rebinds.
const artifactAdoptBatch = 1000

// AdoptArtifactObjects rebinds to the store configured now (current) the
// pages and pending objects recorded in store from, whose objects the
// operator copied there: a batch of at most artifactAdoptBatch rows a
// transaction, each batch audited as artifacts.objects_adopted (target the
// store adopted, version the rows it rebound), until none is left. A
// second call rebinds nothing and writes nothing.
func (s *Store) AdoptArtifactObjects(ctx context.Context, current, from, requestID string) (pages, objects int64, err error) {
	for {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return pages, objects, err
		}
		var p, o int64
		err = tx.QueryRow(ctx, `WITH p AS (UPDATE gateway_artifacts SET storage_store=$1 WHERE id IN(SELECT id FROM gateway_artifacts WHERE storage_key IS NOT NULL AND storage_store=$2 LIMIT $3 FOR UPDATE) RETURNING 1),
 o AS (UPDATE gateway_artifact_pending_objects SET store=$1,attempts=0,last_error='',updated_at=now() WHERE storage_key IN(SELECT storage_key FROM gateway_artifact_pending_objects WHERE store=$2 LIMIT $3 FOR UPDATE) RETURNING 1)
SELECT (SELECT count(*) FROM p),(SELECT count(*) FROM o)`, current, from, artifactAdoptBatch).Scan(&p, &o)
		if err == nil && p+o > 0 {
			_, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES('artifacts.objects_adopted',$1,$2,$3,$4)`, from, auditActor(ctx), requestID, p+o)
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		_ = tx.Rollback(ctx)
		if err != nil {
			return pages, objects, err
		}
		pages, objects = pages+p, objects+o
		if p < artifactAdoptBatch && o < artifactAdoptBatch {
			return pages, objects, nil
		}
	}
}

// ArtifactObjectCounts are the pending objects the settings and the
// metrics report: Pending and Failed (at least one failed attempt) of the
// object store configured now, Orphaned those of a store this gateway no
// longer configures (another bucket, or none: location database), which
// an operator deletes there or adopts; and OtherStorePages, the pages whose
// object is in such a store.
type ArtifactObjectCounts struct {
	Pending         int64 `json:"pending"`
	Failed          int64 `json:"failed"`
	Orphaned        int64 `json:"orphaned"`
	OtherStorePages int64 `json:"other_store_pages"`
}

// otherStorePagesSQL is the SQL of "page a has its object in a store other
// than $1": two ranges of gateway_artifacts_storage_store_idx, one on each
// side of $1, so the pages of the store configured now, which are nearly
// all of them, are never read. A page with no store recorded (before
// migration 454) is one of the store configured now.
const otherStorePagesSQL = `storage_key IS NOT NULL AND (storage_store>'' AND storage_store<$1::text OR storage_store>$1::text)`

// artifactObjectsPendingSQL counts the pending objects against $1 and the
// pages whose object is in another store. With no store configured ($1
// empty) every page with an object counts, whatever it recorded.
func artifactObjectsPendingSQL(store string) string {
	pages := otherStorePagesSQL
	if store == "" {
		pages = `storage_key IS NOT NULL`
	}
	return `SELECT count(*) FILTER (WHERE ` + pendingInStoreSQL(1) + `),count(*) FILTER (WHERE ` + pendingInStoreSQL(1) + ` AND attempts>0),count(*) FILTER (WHERE NOT ` + pendingInStoreSQL(1) + `),
 (SELECT count(*) FROM gateway_artifacts WHERE ` + pages + `)
 FROM gateway_artifact_pending_objects`
}

// ArtifactObjectsPending counts the pending objects against store, the
// object store configured now ("" for none).
func (s *Store) ArtifactObjectsPending(ctx context.Context, store string) (ArtifactObjectCounts, error) {
	var out ArtifactObjectCounts
	err := s.pool.QueryRow(ctx, artifactObjectsPendingSQL(store), store).Scan(&out.Pending, &out.Failed, &out.Orphaned, &out.OtherStorePages)
	return out, err
}

// ResolveArtifactObject drops a pending object once deleted (or found
// referenced), or records a failed attempt with its bounded cause.
func (s *Store) ResolveArtifactObject(ctx context.Context, key string, cause string) error {
	if cause == "" {
		_, err := s.pool.Exec(ctx, `DELETE FROM gateway_artifact_pending_objects WHERE storage_key=$1`, key)
		return err
	}
	if len(cause) > 200 {
		cause = cause[:200]
	}
	_, err := s.pool.Exec(ctx, `UPDATE gateway_artifact_pending_objects SET attempts=attempts+1,last_error=$2,updated_at=now() WHERE storage_key=$1`, key, cause)
	return err
}

// ExpireArtifactPublishes forgets, at most limit at a time, the
// idempotency keys of every user past their window; it returns how many.
func (s *Store) ExpireArtifactPublishes(ctx context.Context, limit int) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM gateway_artifact_publishes WHERE ctid IN(SELECT ctid FROM gateway_artifact_publishes WHERE created_at<=now()-`+artifactIdempotencyWindow+` ORDER BY created_at LIMIT $1)`, limit)
	return tag.RowsAffected(), err
}

// RevokeArtifactPublicLinks reports policy as run by the replica (as
// ReportArtifactLinkPolicy, with loaded) and, when it is the newest policy
// reported in the last five minutes, clears the stored public link of every
// page it no longer lets the public open (public_links off, or a cap below
// public), with an audit row per page, so turning the policy back never
// revives an old link: the page keeps its visibility, and its owner shares
// it again for a new link. It returns how many links it cleared.
//
// The newest policy clears every link it disallows, whatever policy made
// it: a policy with a later epoch is no longer run. A replica on any other
// policy clears none, so during a rolling deploy a replica on the policy
// being left never revokes a link the deployed one allowed.
func (s *Store) RevokeArtifactPublicLinks(ctx context.Context, policy config.ArtifactsPolicy, loaded *time.Duration, requestID string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	newest, err := reportArtifactLinkPolicy(ctx, tx, policy.LinkPolicyID(), loaded, false)
	n := int64(0)
	if err == nil && newest {
		n, err = revokeArtifactPublicLinks(ctx, tx, policy, requestID)
	}
	if err != nil {
		return 0, err
	}
	return n, tx.Commit(ctx)
}

// revokeArtifactPublicLinks clears, in tx, every public link the policy
// no longer allows.
func revokeArtifactPublicLinks(ctx context.Context, tx pgx.Tx, policy config.ArtifactsPolicy, requestID string) (int64, error) {
	args := []any{}
	cap := artifactCapSQL(policy, &args)
	args = append(args, auditActor(ctx), requestID)
	n := len(args)
	tag, err := tx.Exec(ctx, `WITH revoked AS (UPDATE gateway_artifacts a SET public_token=NULL,version=a.version+1 WHERE a.public_token IS NOT NULL AND `+cap+`<4 RETURNING a.id,a.version,a.organization_id)
INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version,organization_id) SELECT 'artifacts.public_link_revoked',id,$`+strconv.Itoa(n-1)+`::text,$`+strconv.Itoa(n)+`::text,version,NULLIF(organization_id,'') FROM revoked`, args...)
	return tag.RowsAffected(), err
}

// ArtifactByIdempotencyKey is the page a publish with this key made, ""
// for none: a retry finds it before writing anything.
func (s *Store) ArtifactByIdempotencyKey(ctx context.Context, owner, key string) (id, sha256 string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT artifact_id,content_sha256 FROM gateway_artifact_publishes WHERE owner_user_id=$1 AND idempotency_key=$2 AND created_at>now()-`+artifactIdempotencyWindow, owner, key).Scan(&id, &sha256)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	return id, sha256, err
}
