package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

var ErrPromptEntitlement = errors.New("prompt feature entitlement denied")

// PublishedPromptForTeam reads only a current publication, never the latest
// draft or an historical revision. A requested revision is an assertion on
// that publication. Team authorization precedes the assertion and projection.
// A non-nil variable map asks for rendering in the same authorized snapshot.
func (s *Store) PublishedPromptForTeam(ctx context.Context, id, team string, revision int, base PromptBase, policy *config.PlanEntitlementsConfig, rights []string, variables *map[string]string) (PromptVersion, []config.PromptMessage, error) {
	var raw *json.RawMessage
	if variables != nil {
		b, err := json.Marshal(*variables)
		if err != nil {
			return PromptVersion{}, nil, err
		}
		if *variables == nil {
			b = []byte("{}")
		}
		value := json.RawMessage(b)
		raw = &value
	}
	return s.PublishedPromptJSONForTeam(ctx, id, team, revision, base, policy, rights, raw, false)
}

func (s *Store) PublishedPromptJSONForTeam(ctx context.Context, id, team string, revision int, base PromptBase, policy *config.PlanEntitlementsConfig, rights []string, variables *json.RawMessage, typedEnabled bool) (PromptVersion, []config.PromptMessage, error) {
	return s.promptJSONForTeam(ctx, id, team, revision, "", base, policy, rights, variables, typedEnabled)
}

// LabeledPromptJSONForTeam reads (and with variables renders) the
// revision a label of the team's prompt points at
// (prompt_labels): any stored revision, published or not, with the same
// owner, base and plan checks as the published read. A label the prompt
// does not have reads as not found; a revision given beside it must be
// the label's (ErrConflict otherwise).
func (s *Store) LabeledPromptJSONForTeam(ctx context.Context, id, team, label string, revision int, base PromptBase, policy *config.PlanEntitlementsConfig, rights []string, variables *json.RawMessage, typedEnabled bool) (PromptVersion, []config.PromptMessage, error) {
	if !config.ValidPromptLabel(label) {
		return PromptVersion{}, nil, ErrPromptNotFound
	}
	return s.promptJSONForTeam(ctx, id, team, revision, label, base, policy, rights, variables, typedEnabled)
}

func (s *Store) promptJSONForTeam(ctx context.Context, id, team string, revision int, label string, base PromptBase, policy *config.PlanEntitlementsConfig, rights []string, variables *json.RawMessage, typedEnabled bool) (PromptVersion, []config.PromptMessage, error) {
	var empty PromptVersion
	if team == "" {
		return empty, nil, ErrPromptNotFound
	}
	tx, err := beginScopedPromptRead(ctx, s.pool, policy != nil)
	if err != nil {
		return empty, nil, err
	}
	defer tx.Rollback(ctx)
	if err = lockPromptOwner(ctx, tx, team); errors.Is(err, ErrIdentityNotFound) {
		return empty, nil, ErrPromptNotFound
	} else if err != nil {
		return empty, nil, err
	}
	state, err := scanPromptState(tx.QueryRow(ctx, `SELECT `+promptStateColumns+` FROM gateway_prompt_states WHERE team=$1 AND id=$2 FOR SHARE`, team, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return empty, nil, ErrPromptNotFound
	} else if err != nil {
		return empty, nil, err
	}
	if state.Deleted || state.Disabled || (label == "" && state.PublishedRevision == nil) || state.BaseFingerprint != base.Fingerprint || (base.Definition != nil && (base.Definition.Team != team || base.Definition.Disabled)) {
		return empty, nil, ErrPromptNotFound
	}
	target := 0
	if label == "" {
		target = *state.PublishedRevision
	} else if err = tx.QueryRow(ctx, `SELECT revision FROM gateway_prompt_labels WHERE team_id=$1 AND prompt_id=$2 AND label=$3 FOR SHARE`, team, id, label).Scan(&target); errors.Is(err, pgx.ErrNoRows) {
		return empty, nil, ErrPromptNotFound
	} else if err != nil {
		return empty, nil, err
	}
	if policy != nil {
		rows, e := queryEntitlementRights(ctx, tx, []string{team}, *policy, rights)
		if e != nil {
			return empty, nil, e
		}
		granted := map[string]bool{}
		for rows.Next() {
			var owner, right string
			if e = rows.Scan(&owner, &right); e != nil {
				rows.Close()
				return empty, nil, e
			}
			if owner == team {
				granted[right] = true
			}
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return empty, nil, e
		}
		for _, right := range rights {
			if !granted[right] {
				return empty, nil, ErrPromptEntitlement
			}
		}
	}
	v, err := promptVersion(ctx, tx, id, team, target)
	if err != nil {
		return empty, nil, err
	}
	if v.Prompt.Team != team || v.BaseFingerprint != base.Fingerprint || v.Prompt.Disabled {
		return empty, nil, ErrPromptNotFound
	}
	if err = checkPromptProfileAccess(ctx, tx, v.Prompt, PromptProfileAccess{JSONSchema: typedEnabled, Entitlements: policy}); err != nil {
		return empty, nil, err
	}
	if revision != 0 && revision != v.Revision {
		return empty, nil, ErrConflict
	}
	var messages []config.PromptMessage
	if variables != nil {
		messages, err = config.RenderPromptJSON(v.Prompt, *variables)
		if errors.Is(err, config.ErrPromptVariableShape) {
			return empty, nil, config.ErrPromptVariableShape
		}
		if err != nil {
			return empty, nil, ErrPromptVariables
		}
	}
	// The caller projects only public content; remove private provenance as a
	// defense in depth even if a future caller accidentally serializes this value.
	v.Actor, v.RequestID = "", ""
	return v, messages, tx.Commit(ctx)
}
