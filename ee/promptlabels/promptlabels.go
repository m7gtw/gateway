// Package promptlabels is the Enterprise prompt labels (prompt_labels):
// named deployments of a prompt version, under the m7gtw Enterprise License.
package promptlabels

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/m7gtw/gateway/internal/eehooks"
)

// Prompt labels and Deploy to (prompt_labels). A label such as
// production or staging points at one stored revision of a prompt and
// belongs to the prompt's team. Reading the labels needs the prompt read
// right; moving one ("Deploy to") is a publication: a global
// administrator, or a member whose current delegation lets the team
// publish the prompt (prompts:publish). Each move is audited and reported
// as prompt_label_deployed in its own transaction; the prompt API reads
// and renders by label, and a request rendered by label records it.

type module struct{ h eehooks.PromptsHost }

func init() {
	route := func(pattern string, handler func(*module) http.HandlerFunc) eehooks.PromptRoute {
		return eehooks.PromptRoute{Pattern: pattern, Handler: func(h eehooks.PromptsHost) http.HandlerFunc { return handler(&module{h: h}) }}
	}
	eehooks.PromptRoutes = append(eehooks.PromptRoutes,
		route("GET /api/admin/prompts/{id}/labels", func(m *module) http.HandlerFunc { return m.listPromptLabels }),
		route("PUT /api/admin/prompts/{id}/labels/{label}", func(m *module) http.HandlerFunc { return m.deployPromptLabel }),
		route("DELETE /api/admin/prompts/{id}/labels/{label}", func(m *module) http.HandlerFunc { return m.removePromptLabel }),
	)
}

func (m *module) promptLabelsReady(w http.ResponseWriter, r *http.Request, write bool) bool {
	if !m.h.PromptsEnabled(w, r, write, false) {
		return false
	}
	if !m.h.Config(r).Features[config.PromptLabelsFlag] {
		m.h.Problem(w, 404, "feature_disabled", "Prompt labels are disabled")
		return false
	}
	return true
}

func (m *module) promptLabelFromRequest(w http.ResponseWriter, r *http.Request) (string, bool) {
	label := r.PathValue("label")
	if !config.ValidPromptLabel(label) {
		m.h.Problem(w, 400, "invalid_label", "A label is 1–32 lowercase letters, digits, - or _, starting with a letter")
		return "", false
	}
	return label, true
}

func (m *module) promptLabelFailure(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrPromptLabelConflict):
		m.h.Problem(w, 409, "label_moved", "The label moved since it was read; refresh before deploying")
	case errors.Is(err, store.ErrPromptLabelCapacity):
		m.h.Problem(w, 409, "label_capacity", "A prompt holds at most 20 labels")
	case errors.Is(err, store.ErrPromptBaseChanged):
		m.h.Problem(w, 409, "base_changed", "That revision was made on another YAML base; deploy a revision of the current base")
	case errors.Is(err, store.ErrPromptDisabled):
		m.h.Problem(w, 409, "prompt_unavailable", "The prompt or that revision is disabled or deleted")
	default:
		m.h.PromptFailure(w, r, err)
	}
}

// listPromptLabels: GET /api/admin/prompts/{id}/labels.
func (m *module) listPromptLabels(w http.ResponseWriter, r *http.Request) {
	if !m.promptLabelsReady(w, r, false) {
		return
	}
	id, ok := m.h.PromptID(w, r)
	if !ok {
		return
	}
	ctx, cancel := m.h.AdminStoreContext(r.Context(), 5*time.Second)
	defer cancel()
	team, err := m.h.PromptReadableTeam(ctx, r, id)
	if err != nil {
		m.h.PromptFailure(w, r, err)
		return
	}
	labels, err := m.h.Store().PromptLabels(ctx, id, team)
	if err != nil {
		m.h.PromptFailure(w, r, err)
		return
	}
	m.h.AdminJSON(w, map[string]any{"prompt_id": id, "team": team, "labels": labels, "can_deploy": m.mayDeployPromptLabel(ctx, r, id, team) == nil})
}

// mayDeployPromptLabel is nil when the session may move the prompt's
// labels: the team's plan includes prompt_labels and, for a team member,
// the current delegation lets it publish this prompt.
func (m *module) mayDeployPromptLabel(ctx context.Context, r *http.Request, id, team string) error {
	c := m.h.Config(r)
	if !c.Features["prompt_management"] {
		return store.ErrPromptDelegationDisabled
	}
	if _, role, _ := m.h.Session(r); role != "admin" {
		access, err := m.h.PromptAccess(ctx, r)
		if err != nil {
			return err
		}
		if !access.Prompts[store.PromptRef{Team: team, ID: id}].Publish {
			return store.ErrPromptDelegationDenied
		}
	}
	entitled, err := m.h.TeamFeatureEntitled(ctx, c, team, config.PromptLabelsFlag)
	if err != nil {
		return err
	}
	if !entitled {
		return errLabelsNotEntitled
	}
	return nil
}

// errLabelsNotEntitled: the team's plan does not include prompt_labels.
var errLabelsNotEntitled = errors.New("the team's plan does not include prompt_labels")

// promptLabelWrite admits a label move or removal: the session may read
// the prompt and move its labels; it answers the store context of a
// prompt write (the delegation and plan state the store proves again in
// its transaction, as for a publication), the team and the prompt's
// current base.
func (m *module) promptLabelWrite(w http.ResponseWriter, r *http.Request, id string) (context.Context, context.CancelFunc, string, store.PromptBase, bool) {
	ctx, cancel, ok := m.h.PromptWriteContext(w, r)
	if !ok {
		return nil, nil, "", store.PromptBase{}, false
	}
	team, err := m.h.PromptReadableTeam(ctx, r, id)
	if err == nil {
		err = m.mayDeployPromptLabel(ctx, r, id, team)
	}
	if errors.Is(err, errLabelsNotEntitled) {
		cancel()
		m.h.Problem(w, 403, "entitlement_forbidden", "The team's plan does not include prompt labels")
		return nil, nil, "", store.PromptBase{}, false
	}
	if err != nil {
		cancel()
		m.h.PromptFailure(w, r, err)
		return nil, nil, "", store.PromptBase{}, false
	}
	base, err := m.h.PromptBase(r, id, team)
	if err != nil {
		cancel()
		m.h.PromptFailure(w, r, err)
		return nil, nil, "", store.PromptBase{}, false
	}
	// The move is made on the base in force now; the store refuses a
	// prompt or a revision of another one.
	fingerprint := base.Fingerprint
	base.ExpectedFingerprint = &fingerprint
	return store.WithAuditActor(ctx, m.h.ConsoleActor(r)), cancel, team, base, true
}

// deployPromptLabel: PUT /api/admin/prompts/{id}/labels/{label} with
// {"revision": n} or {"from_label": "staging"}, and optionally
// "expected_revision" (the label's revision the caller saw; 0: new).
func (m *module) deployPromptLabel(w http.ResponseWriter, r *http.Request) {
	if !m.promptLabelsReady(w, r, true) {
		return
	}
	id, ok := m.h.PromptID(w, r)
	if !ok {
		return
	}
	label, ok := m.promptLabelFromRequest(w, r)
	if !ok {
		return
	}
	var in struct {
		Revision         int    `json:"revision"`
		FromLabel        string `json:"from_label"`
		ExpectedRevision *int   `json:"expected_revision"`
		ExpectedVersion  *int64 `json:"expected_version"`
	}
	raw, valid := m.h.ReadJSONObject(w, r, 4<<10, 4)
	if !valid || !m.h.DecodeJSONBytes(w, raw, &in) {
		return
	}
	if (in.FromLabel == "") == (in.Revision == 0) || in.Revision < 0 || in.Revision > config.MaxPromptRevisions || (in.FromLabel != "" && (!config.ValidPromptLabel(in.FromLabel) || in.FromLabel == label)) || (in.ExpectedRevision != nil && (*in.ExpectedRevision < 0 || *in.ExpectedRevision > config.MaxPromptRevisions)) || (in.ExpectedVersion != nil && *in.ExpectedVersion < 0) {
		m.h.Problem(w, 400, "invalid_request", "Give a revision from 1 to 100 or another label to copy from, not both")
		return
	}
	ctx, cancel, team, base, ok := m.promptLabelWrite(w, r, id)
	if !ok {
		return
	}
	defer cancel()
	ectx, recorded := m.h.PromptEventContext(ctx, r)
	out, previous, err := m.h.Store().DeployPromptLabel(ectx, store.PromptLabelDeploy{ID: id, Team: team, Label: label, Revision: in.Revision, FromLabel: in.FromLabel, Expected: in.ExpectedRevision, ExpectedVersion: in.ExpectedVersion, RequestID: m.h.RequestID(r), Base: base, Profile: store.PromptProfileAccess{JSONSchema: m.h.Config(r).Features["prompt_json_schema"]}})
	if err != nil {
		m.promptLabelFailure(w, r, err)
		return
	}
	m.h.PromptEventsRecorded(r.Context(), recorded())
	m.h.AdminJSON(w, map[string]any{"prompt_id": id, "team": team, "label": out, "previous_revision": previous})
}

// removePromptLabel: DELETE /api/admin/prompts/{id}/labels/{label}.
func (m *module) removePromptLabel(w http.ResponseWriter, r *http.Request) {
	if !m.promptLabelsReady(w, r, true) {
		return
	}
	id, ok := m.h.PromptID(w, r)
	if !ok {
		return
	}
	label, ok := m.promptLabelFromRequest(w, r)
	if !ok {
		return
	}
	ctx, cancel, team, base, ok := m.promptLabelWrite(w, r, id)
	if !ok {
		return
	}
	defer cancel()
	if err := m.h.Store().RemovePromptLabel(ctx, id, team, label, m.h.RequestID(r), base); err != nil {
		if errors.Is(err, store.ErrPromptNotFound) {
			m.h.Problem(w, 404, "label_not_found", "The prompt has no such label")
			return
		}
		m.promptLabelFailure(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
