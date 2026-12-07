package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/store"
	"go.yaml.in/yaml/v3"
)

// Identity import (gitops_source_of_truth): a one-off command that
// creates the teams and invites the users a file lists. It is not a sync:
// it never edits or removes an existing team, user or membership, and a
// second run of the same file invites nobody twice.

// IdentityImport is the file format.
type IdentityImport struct {
	Teams []IdentityImportTeam `yaml:"teams"`
	Users []IdentityImportUser `yaml:"users"`
}

type IdentityImportTeam struct {
	Name           string `yaml:"name"`
	OrganizationID string `yaml:"organization_id,omitempty"`
}

type IdentityImportUser struct {
	Name  string   `yaml:"name"`
	Role  string   `yaml:"role"`
	Teams []string `yaml:"teams,omitempty"`
}

// IdentityImportRow is the outcome of one row: create, exists or invite in
// a dry run; created, existing, invited or already_invited when applied.
// Token is the single-use invitation credential, shown once.
type IdentityImportRow struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Action string `json:"action"`
	ID     string `json:"id,omitempty"`
	Token  string `json:"token,omitempty"`
}

var importRoles = map[string]bool{"admin": true, "viewer": true, "operator": true, "user": true, "team_admin": true, "team_viewer": true}

// ParseIdentityImport reads and validates the file, bounded to 1,000 rows.
func ParseIdentityImport(data []byte) (IdentityImport, error) {
	var doc IdentityImport
	decoder := yaml.NewDecoder(strings.NewReader(string(data)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&doc); err != nil {
		return doc, fmt.Errorf("invalid import file: %w", err)
	}
	if len(doc.Teams)+len(doc.Users) == 0 || len(doc.Teams)+len(doc.Users) > 1000 {
		return doc, errors.New("an import file lists 1 to 1000 teams and users")
	}
	teams := map[string]bool{}
	for i, t := range doc.Teams {
		t.Name = strings.TrimSpace(t.Name)
		doc.Teams[i].Name = t.Name
		if len(t.Name) < 2 || len(t.Name) > 128 || strings.ContainsAny(t.Name, "\r\n\x00") || teams[t.Name] {
			return doc, fmt.Errorf("team %d: name must be 2 to 128 characters and unique", i+1)
		}
		teams[t.Name] = true
	}
	for i, u := range doc.Users {
		doc.Users[i].Name = strings.TrimSpace(u.Name)
		if len(doc.Users[i].Name) < 2 || len(doc.Users[i].Name) > 128 || strings.ContainsAny(u.Name, "\r\n\x00") {
			return doc, fmt.Errorf("user %d: name must be 2 to 128 characters", i+1)
		}
		if !importRoles[u.Role] {
			return doc, fmt.Errorf("user %d: role must be admin, viewer, operator, user, team_admin or team_viewer", i+1)
		}
		if corekit.ScopedConsoleRole(u.Role) && len(u.Teams) == 0 {
			return doc, fmt.Errorf("user %d: a team-scoped role needs at least one team", i+1)
		}
	}
	return doc, nil
}

// ImportIdentities applies, or with apply false previews, an import file.
func (s *Server) ImportIdentities(ctx context.Context, data []byte, apply bool, requestID string) ([]IdentityImportRow, error) {
	if s.store == nil {
		return nil, errNoStorage
	}
	doc, err := ParseIdentityImport(data)
	if err != nil {
		return nil, err
	}
	if len(doc.Users) > 0 && !s.config.Load().Features["user_invitations"] {
		return nil, errors.New("user rows are invitations and need the user_invitations flag")
	}
	sum := sha256.Sum256(data)
	batch := "import:" + hex.EncodeToString(sum[:16])
	existing, err := s.store.ListTeams(ctx)
	if err != nil {
		return nil, err
	}
	byName := map[string]string{}
	for _, t := range existing {
		byName[t.Name] = t.ID
	}
	ctx = store.WithAuditActor(ctx, "identity-import")
	rows := []IdentityImportRow{}
	for _, t := range doc.Teams {
		row := IdentityImportRow{Kind: "team", Name: t.Name}
		switch id, ok := byName[t.Name]; {
		case ok:
			row.Action, row.ID = "exists", id
			if apply {
				row.Action = "existing"
			}
		case !apply:
			row.Action = "create"
		default:
			org := t.OrganizationID
			if org == "" {
				org = config.DefaultOrganizationID
			}
			created, err := s.store.CreateTeamInOrganization(ctx, t.Name, org, requestID)
			if err != nil {
				return rows, fmt.Errorf("team %q: %w", t.Name, err)
			}
			row.Action, row.ID = "created", created.ID
			byName[t.Name] = created.ID
		}
		rows = append(rows, row)
	}
	c := s.config.Load()
	expires := time.Now().Add(time.Duration(config.DefaultInvitationExpiryHours) * time.Hour)
	for i, u := range doc.Users {
		row := IdentityImportRow{Kind: "user", Name: u.Name, Action: "invite"}
		teamIDs := []string{}
		for _, name := range u.Teams {
			id, ok := byName[name]
			if !ok && apply {
				return rows, fmt.Errorf("user %q: team %q does not exist", u.Name, name)
			}
			teamIDs = append(teamIDs, id)
		}
		if apply {
			token := "gw_invite_" + corekit.RandomHex(32)
			delivery := store.InvitationDelivery{SSOOnly: invitationSSOOnly(c)}
			inv, created, err := s.store.CreateInvitationDelivered(ctx, "inv_"+corekit.RandomHex(12), u.Name, u.Role, teamIDs, nil, invitationDigest(token, delivery.SSOOnly), expires, batch, i+1, delivery, "identity-import", requestID)
			if err != nil {
				return rows, fmt.Errorf("user %q: %w", u.Name, err)
			}
			row.ID, row.Action = inv.ID, "already_invited"
			if created {
				row.Action, row.Token = "invited", token
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}
