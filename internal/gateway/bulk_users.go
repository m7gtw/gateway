package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
)

const maxBulkRows = 200

var bulkKeyPattern = lazyregexp.New(`^[A-Za-z0-9_-]{8,64}$`)

type bulkRowResult struct {
	Row        int               `json:"row"`
	Name       string            `json:"name"`
	Status     string            `json:"status"` // valid, invalid, created, existing, failed
	Error      string            `json:"error,omitempty"`
	Invitation *store.Invitation `json:"invitation,omitempty"`
	Token      string            `json:"token,omitempty"`
	AcceptPath string            `json:"accept_path,omitempty"`
}

// bulkInviteUsers turns rows into invitations, never into users with secrets,
// so an imported list or its CSV source carries no credentials. The preview
// validates every row; apply runs only when all rows are valid and reports a
// result per row. The idempotency key makes a retry return existing rows.
func (s *Server) bulkInviteUsers(w http.ResponseWriter, r *http.Request) {
	session, ok := s.invitationsEnabled(w, r, true)
	if !ok {
		return
	}
	if !s.current(r).Features["user_bulk_management"] {
		problem(w, 404, "feature_disabled", "Bulk user management is disabled")
		return
	}
	var body struct {
		DryRun         *bool             `json:"dry_run"`
		IdempotencyKey string            `json:"idempotency_key"`
		ExpiresInHours int               `json:"expires_in_hours"`
		Rows           []invitationInput `json:"rows"`
	}
	// Larger than single-identity bodies: up to 200 rows of bounded fields.
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&body) != nil || d.Decode(new(any)) != io.EOF {
		problem(w, 400, "invalid_request", "Invalid JSON body")
		return
	}
	if body.DryRun == nil || len(body.Rows) == 0 || len(body.Rows) > maxBulkRows || (!*body.DryRun && !bulkKeyPattern.MatchString(body.IdempotencyKey)) {
		problem(w, 400, "invalid_bulk", "Send dry_run, 1–200 rows and, to apply, an idempotency_key of 8–64 letters, digits, _ or -")
		return
	}
	results := make([]bulkRowResult, len(body.Rows))
	names := map[string]int{}
	prepared := make([]struct {
		name  string
		roles map[string]string
	}, len(body.Rows))
	invalid := 0
	for i, row := range body.Rows {
		if row.ExpiresInHour == 0 {
			row.ExpiresInHour = body.ExpiresInHours
		}
		body.Rows[i] = row
		results[i] = bulkRowResult{Row: i + 1, Name: strings.TrimSpace(row.Name), Status: "valid"}
		name, roles, reason := s.prepareInvitation(r, row)
		if reason == "" && row.Email != "" {
			reason = "e-mail delivery applies to single invitations"
		}
		if reason == "" && row.OrganizationID != nil {
			reason = "organization_id applies to single invitations"
		}
		if reason == "" {
			key := strings.ToLower(name)
			if first, seen := names[key]; seen {
				reason = "duplicate name in this import (row " + corekit.Itoa(first) + ")"
			} else {
				names[key] = i + 1
			}
		}
		if reason != "" {
			results[i].Status, results[i].Error = "invalid", reason
			invalid++
			continue
		}
		prepared[i].name, prepared[i].roles = name, roles
	}
	if *body.DryRun || invalid > 0 {
		status := 200
		if !*body.DryRun {
			status = 400
		}
		corekit.WriteJSON(w, status, map[string]any{"dry_run": *body.DryRun, "applied": false, "valid": len(body.Rows) - invalid, "invalid": invalid, "rows": results})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	created, existing, failed := 0, 0, 0
	for i, row := range body.Rows {
		token := "gw_invite_" + corekit.RandomHex(32)
		sso := invitationSSOOnly(s.current(r))
		digest := invitationDigest(token, sso)
		inv, isNew, err := s.store.CreateInvitationDelivered(ctx, "inv_"+corekit.RandomHex(12), prepared[i].name, row.Role, row.TeamIDs, prepared[i].roles, digest, time.Now().Add(time.Duration(row.ExpiresInHour)*time.Hour), body.IdempotencyKey, i+1, store.InvitationDelivery{SSOOnly: sso}, corekit.ConsoleActor(session), requestIDOf(r))
		switch {
		case err != nil:
			results[i].Status, results[i].Error = "failed", "invitation could not be saved; retry with the same idempotency_key"
			failed++
		case isNew:
			results[i].Status, results[i].Invitation, results[i].Token, results[i].AcceptPath = "created", &inv, token, "/ui/#invite="+token
			created++
		default:
			// The token of an existing row was shown once already and is not
			// recoverable; revoke and reissue it if it was lost.
			results[i].Status, results[i].Invitation = "existing", &inv
			existing++
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	corekit.WriteJSON(w, 200, map[string]any{"dry_run": false, "applied": true, "created": created, "existing": existing, "failed": failed, "rows": results})
}
