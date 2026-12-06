package gateway

import (
	"context"
	"errors"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/corekit"
	"github.com/m7gtw/gateway/internal/lazyregexp"
	"github.com/m7gtw/gateway/internal/store"
	"net/http"
	"strings"
	"time"
)

// Per-end-user deletion (flag end_user_deletion, global admin with
// retention:manage). The request names one team and one end-user value, as
// recorded from X-Gateway-End-User or the OpenAI user field; matching is
// exact and never crosses teams.

const endUserDeletionBatch = 500

// endUserBatchBound is one worker batch's own database bound; a raised
// storage.database.background_timeout gives it more.
const endUserBatchBound = 5 * time.Second

var endUserDeletionID = lazyregexp.New(`^eud_[a-f0-9]{32}$`)

// endUserSettle is the longest a request admitted before a job's cutoff
// can still run and then record usage: the longest stream clock (network
// default or any model override) or Realtime session, plus a minute.
func endUserSettle(c *config.Config) time.Duration {
	longest := c.StreamClocks(nil).MaxDuration
	for i := range c.Models {
		if d := c.StreamClocks(&c.Models[i]).MaxDuration; d > longest {
			longest = d
		}
	}
	if d := c.Realtime.SessionCeiling(); d > longest {
		longest = d
	}
	return max(longest+time.Minute, store.EndUserMinSettle)
}

func (s *Server) endUserDeletionProblem(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrLegalHoldActive):
		problem(w, 409, "legal_hold_active", "An active legal hold blocks end-user deletion; release it first")
	case errors.Is(err, store.ErrEndUserDeletionNotFound):
		problem(w, 404, "not_found", "End-user deletion not found")
	case errors.Is(err, store.ErrTeamForbidden):
		problem(w, 403, "role_forbidden", "Global administrator required")
	case errors.Is(err, store.ErrCustomerInvalid):
		problem(w, 400, "invalid_customer", "team, customer_org and customer_member must be valid IDs")
	default:
		s.fail(w, r, 503, "storage_unavailable", "End-user deletion storage temporarily unavailable", err)
	}
}

func (s *Server) requestEndUserDeletion(w http.ResponseWriter, r *http.Request) {
	if !s.governanceEnabled(w, r, true, "end_user_deletion", "End-user deletion") {
		return
	}
	var in struct {
		Team    string `json:"team"`
		EndUser string `json:"end_user"`
		// CustomerOrg and CustomerMember name a customer portal member
		// instead of an end user.
		CustomerOrg    string `json:"customer_org"`
		CustomerMember string `json:"customer_member"`
		DryRun         bool   `json:"dry_run"`
		Confirm        bool   `json:"confirm"`
	}
	if !decodeIdentity(w, r, &in) {
		return
	}
	team, okTeam := governanceText(in.Team, 128, true)
	if !okTeam || strings.Contains(team, "/") {
		problem(w, 400, "invalid_team", "team is the exact team ID (1-128 printable characters, no '/')")
		return
	}
	if in.CustomerOrg != "" || in.CustomerMember != "" {
		if in.EndUser != "" {
			problem(w, 400, "invalid_subject", "Name either end_user or customer_org with customer_member")
			return
		}
		s.customerErasureRequest(w, r, team, in.CustomerOrg, in.CustomerMember, in.DryRun, in.Confirm)
		return
	}
	// The value is matched byte for byte, as validEndUser accepted it at
	// ingress: no trimming or case folding.
	if !corekit.ValidEndUser(in.EndUser) {
		problem(w, 400, "invalid_end_user", "end_user must be the exact recorded value (1-128 printable characters)")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 8*time.Second)
	defer cancel()
	if in.DryRun {
		counts, err := s.store.CountEndUserData(ctx, team, in.EndUser)
		if err != nil {
			s.endUserDeletionProblem(w, r, err)
			return
		}
		if err = s.store.AuditEndUserDryRun(ctx, team, requestIDOf(r), counts.UsageEvents); err != nil {
			s.endUserDeletionProblem(w, r, err)
			return
		}
		holds, err := s.store.ActiveLegalHolds(ctx)
		if err != nil {
			s.endUserDeletionProblem(w, r, err)
			return
		}
		corekit.WriteManagedJSON(w, 200, map[string]any{"dry_run": true, "team": team, "counts": counts, "blocked_by_legal_hold": holds > 0})
		return
	}
	if !in.Confirm {
		problem(w, 400, "confirmation_required", "Set confirm to true to erase this end user's stored data; run with dry_run first to see the counts")
		return
	}
	session, _ := s.readSession(r)
	job, created, err := s.store.RequestEndUserDeletion(ctx, session.UserID, team, in.EndUser, requestIDOf(r))
	if err != nil {
		s.endUserDeletionProblem(w, r, err)
		return
	}
	// Run the first batches inline so small erasures finish in the
	// response; the worker resumes anything left.
	job = s.drainEndUserDeletion(ctx, job, 5*time.Second)
	if created {
		corekit.WriteManagedJSON(w, 201, job)
		return
	}
	corekit.WriteManagedJSON(w, 200, job)
}

func (s *Server) drainEndUserDeletion(ctx context.Context, job store.EndUserDeletionJob, budget time.Duration) store.EndUserDeletionJob {
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		next, more, err := s.store.ProcessEndUserDeletion(ctx, job.ID, endUserDeletionBatch, endUserSettle(s.config.Load()))
		if err != nil {
			s.log.WarnContext(ctx, "end_user_deletion_batch_failed", "job_id", job.ID, "error", err)
			break
		}
		if next.ID == "" {
			break // locked by the worker or already completed
		}
		job = next
		if job.State == "completed" {
			s.log.InfoContext(ctx, "end_user_deletion_completed", "job_id", job.ID, "usage_events", job.Counts.UsageEvents, "durable_receipts", job.Counts.DurableReceipts, "content_captures", job.Counts.ContentCaptures, "client_sources", job.Counts.ClientSources)
		}
		if !more {
			break
		}
	}
	if fresh, err := s.store.EndUserDeletion(ctx, job.ID); err == nil {
		job = fresh
	}
	return job
}

func (s *Server) listEndUserDeletions(w http.ResponseWriter, r *http.Request) {
	if !s.governanceEnabled(w, r, false, "end_user_deletion", "End-user deletion") {
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	jobs, err := s.store.EndUserDeletions(ctx, 100)
	if err != nil {
		s.endUserDeletionProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, map[string]any{"jobs": jobs})
}

func (s *Server) getEndUserDeletion(w http.ResponseWriter, r *http.Request) {
	if !s.governanceEnabled(w, r, false, "end_user_deletion", "End-user deletion") {
		return
	}
	id := r.PathValue("id")
	if !endUserDeletionID.MatchString(id) {
		problem(w, 404, "not_found", "End-user deletion not found")
		return
	}
	ctx, cancel := s.adminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	job, err := s.store.EndUserDeletion(ctx, id)
	if err != nil {
		s.endUserDeletionProblem(w, r, err)
		return
	}
	corekit.WriteManagedJSON(w, 200, job)
}

// runEndUserDeletions resumes open jobs within a 20 s budget per tick. It
// runs with the flag off too: an accepted erasure request is finished.
func (s *Server) runEndUserDeletions(ctx context.Context) {
	if s.store == nil {
		return
	}
	deadline := time.Now().Add(20 * time.Second)
	worked := map[string]bool{}
	failures := 0
	for time.Now().Before(deadline) && ctx.Err() == nil {
		batch, cancel := s.backgroundStoreContext(store.WithAuditActor(ctx, "system:end-user-deletion"), endUserBatchBound)
		job, more, err := s.store.ProcessEndUserDeletion(batch, "", endUserDeletionBatch, endUserSettle(s.config.Load()))
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.log.ErrorContext(ctx, "end_user_deletion_failed", "job_id", job.ID, "error", err)
			// The failed job moved to the back of the queue (updated_at);
			// others still run, but a persistent outage ends the tick.
			if failures++; failures >= 3 {
				return
			}
			continue
		}
		if job.ID == "" {
			return
		}
		if job.State == "completed" {
			s.log.InfoContext(ctx, "end_user_deletion_completed", "job_id", job.ID, "usage_events", job.Counts.UsageEvents, "durable_receipts", job.Counts.DurableReceipts, "content_captures", job.Counts.ContentCaptures, "client_sources", job.Counts.ClientSources)
		}
		// A job that made no progress twice in this tick (held, waiting or
		// locked) ends the tick; the others rotate by updated_at.
		if !more && worked[job.ID] {
			return
		}
		worked[job.ID] = true
	}
}
