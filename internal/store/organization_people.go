package store

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

// People operations of an organization admin (organization_admins):
// invitations carry the organization of whoever issued them, and a pending
// JIT user is routed to the one organization that lists its verified e-mail
// domain, so that organization's admin can approve or reject it. Every
// read and write filters on the stored organization, never on one taken
// from the request.

func migrateOrganizationPeople(ctx context.Context, tx pgx.Tx) error {
	var exists bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_schema_migrations WHERE version=176)`).Scan(&exists); e != nil || exists {
		return e
	}
	// Both columns are additive: an older binary ignores them, so its
	// invitations carry no organization and its JIT users stay gateway-wide.
	_, e := tx.Exec(ctx, `ALTER TABLE gateway_console_invitations ADD COLUMN organization_id TEXT REFERENCES gateway_organizations(id);
CREATE INDEX gateway_console_invitations_organization_idx ON gateway_console_invitations(organization_id,created_at DESC) WHERE organization_id IS NOT NULL;
ALTER TABLE gateway_organizations ADD COLUMN jit_email_domains TEXT[] NOT NULL DEFAULT ARRAY[]::text[] CHECK(cardinality(jit_email_domains)<=50);
INSERT INTO gateway_schema_migrations(version) VALUES(176)`)
	return e
}

// invitationScope is the organization an invitation created in ctx is
// stored with, before the checks: an organization admin's own, or the one
// a global administrator assigned; none otherwise. A bulk import's key
// belongs to it too.
func invitationScope(ctx context.Context) string {
	if org := organizationScope(ctx); org != "" {
		return org
	}
	org, _ := userOrganization(ctx)
	return org
}

// invitationOrganization returns the organization an invitation created in
// ctx belongs to: an organization admin's own, or the one a global
// administrator assigned. It checks, in the invitation transaction, that the
// organization is active, that the role is team-scoped and that every team
// belongs to it.
func invitationOrganization(ctx context.Context, tx pgx.Tx, role string, teams []string) (string, error) {
	org := invitationScope(ctx)
	if org == "" {
		return "", nil
	}
	if !scopedUserRole(role) {
		return "", ErrOrganizationScope
	}
	var active bool
	if err := tx.QueryRow(ctx, `SELECT deleted_at IS NULL FROM gateway_organizations WHERE id=$1 FOR SHARE`, org).Scan(&active); errors.Is(err, pgx.ErrNoRows) || err == nil && !active {
		return "", ErrIdentityNotFound
	} else if err != nil {
		return "", err
	}
	for _, team := range teams {
		var teamOrg string
		if err := tx.QueryRow(ctx, `SELECT organization_id FROM gateway_teams WHERE id=$1 AND deleted_at IS NULL`, team).Scan(&teamOrg); errors.Is(err, pgx.ErrNoRows) {
			return "", ErrIdentityNotFound
		} else if err != nil {
			return "", err
		}
		if teamOrg != org {
			return "", ErrOrganizationScope
		}
	}
	return org, nil
}

// routeJITUser places a new JIT user in the one active organization whose
// jit_email_domains lists the domain of its verified e-mail. No match, or
// more than one, leaves it gateway-wide (the global administrator decides).
func routeJITUser(ctx context.Context, tx pgx.Tx, userID, email string) error {
	if !organizationAdminsOn(ctx) {
		return nil
	}
	at := strings.LastIndexByte(email, '@')
	if at < 1 || at == len(email)-1 {
		return nil
	}
	domain := strings.ToLower(email[at+1:])
	var orgs []string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(array_agg(id ORDER BY id),ARRAY[]::text[]) FROM gateway_organizations WHERE deleted_at IS NULL AND $1=ANY(jit_email_domains)`, domain).Scan(&orgs); err != nil {
		return err
	}
	if len(orgs) != 1 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE gateway_console_users SET organization_id=$2 WHERE id=$1`, userID, orgs[0])
	return err
}

type organizationJITDomainsKey struct{}

// WithOrganizationJITDomains sets the JIT routing domains an organization
// create or update writes in its own transaction; without it, an update
// keeps the stored ones.
func WithOrganizationJITDomains(ctx context.Context, domains []string) context.Context {
	v := append([]string{}, domains...)
	return context.WithValue(ctx, organizationJITDomainsKey{}, &v)
}

func organizationJITDomains(ctx context.Context) ([]string, bool) {
	v, _ := ctx.Value(organizationJITDomainsKey{}).(*[]string)
	if v == nil {
		return []string{}, false
	}
	return *v, true
}

// invitationIssuerLive refuses, at acceptance, an organization invitation
// whose issuer was an organization admin that no longer holds that
// authority: disabled, demoted, moved to another organization, or the
// multi-tenant mode turned off. A global administrator's invitation keeps
// its placement.
func invitationIssuerLive(ctx context.Context, tx pgx.Tx, inv Invitation) error {
	if inv.OrganizationID == "" || !strings.HasPrefix(inv.CreatedBy, "usr_") {
		return nil
	}
	var role string
	var orgAdmin, active bool
	var org string
	err := tx.QueryRow(ctx, `SELECT role,organization_admin,disabled_at IS NULL,COALESCE(organization_id,'') FROM gateway_console_users WHERE id=$1 FOR SHARE`, inv.CreatedBy).Scan(&role, &orgAdmin, &active, &org)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInvitationInvalid
	}
	if err != nil {
		return err
	}
	if !active || !orgAdmin && role != "admin" || orgAdmin && (org != inv.OrganizationID || !organizationAdminsOn(ctx)) {
		return ErrInvitationInvalid
	}
	return nil
}

// TenantExists reports an active organization, the subject of a tenant
// quota or rate policy.
func (s *Store) TenantExists(ctx context.Context, id string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_organizations WHERE id=$1 AND deleted_at IS NULL)`, id).Scan(&ok)
	return ok, err
}

type requireVerifiedEmailKey struct{}

// WithRequireVerifiedEmail makes an SSO invitation claim refuse an identity
// without a verified e-mail (admin.invitation_email.require_verified_email).
func WithRequireVerifiedEmail(ctx context.Context) context.Context {
	return context.WithValue(ctx, requireVerifiedEmailKey{}, true)
}

func requireVerifiedEmail(ctx context.Context) bool {
	v, _ := ctx.Value(requireVerifiedEmailKey{}).(bool)
	return v
}
