package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/config"
)

func validatePromptBase(base PromptBase) error {
	if base.Definition == nil {
		if base.Fingerprint != "" {
			return ErrPromptBaseChanged
		}
		return nil
	}
	fingerprint, err := config.PromptFingerprint(*base.Definition)
	if err != nil {
		return err
	}
	if fingerprint != base.Fingerprint {
		return ErrPromptBaseChanged
	}
	return nil
}

// promptCapacity bounds the registry: the stored prompts, and the stored
// prompts with the YAML ones, each counted once by its team and ID.
func promptCapacity(ctx context.Context, tx pgx.Tx, id, team string, base PromptBase) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(714662127)`); err != nil {
		return err
	}
	var persisted, combined int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM gateway_prompt_states`).Scan(&persisted); err != nil {
		return err
	}
	if persisted >= config.MaxPromptEntries {
		return ErrPromptCapacity
	}
	teams, ids := make([]string, 0, len(base.Declared)), make([]string, 0, len(base.Declared))
	declared := false
	for _, ref := range base.Declared {
		teams, ids = append(teams, ref.Team), append(ids, ref.ID)
		declared = declared || ref == PromptRef{Team: team, ID: id}
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT team,id FROM gateway_prompt_states UNION SELECT * FROM unnest($1::text[],$2::text[])) entries`, teams, ids).Scan(&combined); err != nil {
		return err
	}
	if (!declared && combined >= config.MaxPromptEntries) || combined > config.MaxPromptEntries {
		return ErrPromptCapacity
	}
	return nil
}

func writePromptRevision(ctx context.Context, tx pgx.Tx, p config.PromptDefinition, expected int64, base PromptBase, override bool, requestID string) (PromptState, error) {
	state, err := readPromptState(ctx, tx, p.ID, p.Team, true)
	if errors.Is(err, ErrPromptNotFound) {
		if expected != 0 {
			return state, ErrConflict
		}
		if err := promptCapacity(ctx, tx, p.ID, p.Team, base); err != nil {
			return state, err
		}
		state = PromptState{ID: p.ID, Team: p.Team}
	} else if err != nil {
		return state, err
	} else if state.Version != expected || state.Team != p.Team {
		return state, ErrConflict
	}
	if base.Definition != nil && (base.Definition.ID != p.ID || base.Definition.Team != p.Team) {
		return state, ErrConflict
	}
	if state.RevisionCount >= config.MaxPromptRevisions {
		return state, ErrPromptCapacity
	}
	if state.BaseFingerprint != base.Fingerprint {
		state.PublishedRevision = nil
	}
	state.Version++
	state.CurrentRevision++
	state.RevisionCount++
	state.Name = p.Name
	state.Description = p.Description
	state.Disabled = p.Disabled
	state.Deleted = false
	state.Override = override
	state.BaseFingerprint = base.Fingerprint
	body, err := json.Marshal(p)
	if err != nil {
		return state, err
	}
	if len(body) > config.MaxPromptJSONBytes {
		return state, ErrPromptCapacity
	}
	hash, err := config.PromptFingerprint(p)
	if err != nil {
		return state, err
	}
	source := "yaml"
	if override {
		source = "console"
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_prompt_states(id,team,name,description,version,current_revision,published_revision,revision_count,is_override,disabled,deleted,base_fingerprint) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,false,$11) ON CONFLICT(team,id) DO UPDATE SET name=EXCLUDED.name,description=EXCLUDED.description,version=EXCLUDED.version,current_revision=EXCLUDED.current_revision,published_revision=EXCLUDED.published_revision,revision_count=EXCLUDED.revision_count,is_override=EXCLUDED.is_override,disabled=EXCLUDED.disabled,deleted=false,base_fingerprint=EXCLUDED.base_fingerprint,updated_at=clock_timestamp()`, state.ID, state.Team, state.Name, state.Description, state.Version, state.CurrentRevision, state.PublishedRevision, state.RevisionCount, state.Override, state.Disabled, state.BaseFingerprint)
	if err != nil {
		return state, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_prompt_revisions(team,prompt_id,revision,content_hash,base_fingerprint,source,body,actor,request_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, state.Team, state.ID, state.CurrentRevision, hash, base.Fingerprint, source, string(body), auditActor(ctx), requestID)
	if err != nil {
		return state, err
	}
	return readPromptState(ctx, tx, state.ID, state.Team, false)
}

func auditPrompt(ctx context.Context, tx pgx.Tx, state PromptState, action, requestID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,$5)`, action, "prompt:"+state.ID, auditActor(ctx), requestID, state.Version)
	return err
}

func (s *Store) SavePrompt(ctx context.Context, p config.PromptDefinition, expected int64, base PromptBase, requestID string) (PromptState, error) {
	if err := config.ValidatePrompt(p); err != nil {
		return PromptState{}, err
	}
	if err := validatePromptBase(base); err != nil {
		return PromptState{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return PromptState{}, err
	}
	defer tx.Rollback(ctx)
	proof, err := beginPromptMutation(ctx, tx, p.ID, p.Team, "prompts:write", base)
	if err != nil {
		return PromptState{}, err
	}
	if proof.scoped {
		if p.Disabled {
			return PromptState{}, ErrPromptDraftOnly
		}
		access := PromptProfileAccess{JSONSchema: proof.context.config.Features["prompt_json_schema"]}
		if proof.context.config.Features["feature_plan_entitlements"] {
			policy := proof.context.config.EntitlementPolicy()
			access.Entitlements = &policy
		}
		if err = checkPromptProfileAccess(ctx, tx, p, access); err != nil {
			return PromptState{}, err
		}
	}
	if err = promptMutationLicense(ctx, tx, proof, false); err != nil {
		return PromptState{}, err
	}
	// A console prompt is created when its team holds no prompt of its ID
	// yet, or only a deleted one; a prompt the YAML declares was created
	// with the file (ReconcileYAMLPrompts).
	prior, priorErr := readPromptState(ctx, tx, p.ID, p.Team, false)
	created := base.Definition == nil && (errors.Is(priorErr, ErrPromptNotFound) || priorErr == nil && prior.Deleted)
	if priorErr != nil && !errors.Is(priorErr, ErrPromptNotFound) {
		return PromptState{}, priorErr
	}
	// With prompt_tracking, saving exactly the current draft
	// again creates no revision: revisions stay the versions that differ,
	// so traffic and metrics per revision are not split by no-op saves.
	if unchangedSaves(ctx) && priorErr == nil && !prior.Deleted && prior.Version == expected && prior.BaseFingerprint == base.Fingerprint {
		if hash, err := config.PromptFingerprint(p); err == nil {
			var current string
			if err = tx.QueryRow(ctx, `SELECT content_hash FROM gateway_prompt_revisions WHERE team=$1 AND prompt_id=$2 AND revision=$3`, p.Team, p.ID, prior.CurrentRevision).Scan(&current); err == nil && current == hash {
				return prior, tx.Commit(ctx)
			}
		}
	}
	state, err := writePromptRevision(ctx, tx, p, expected, base, true, requestID)
	if err != nil {
		return state, err
	}
	if err = auditPrompt(ctx, tx, state, "prompt.set", requestID); err != nil {
		return state, err
	}
	if created {
		if err = recordPromptEvent(ctx, tx, config.PromptCreatedEvent, state, state.CurrentRevision, 0, p.Name, requestID); err != nil {
			return state, err
		}
	}
	return state, tx.Commit(ctx)
}

// declaredTeam is the team of a base's YAML definition, empty without one.
func declaredTeam(base PromptBase) string {
	if base.Definition == nil {
		return ""
	}
	return base.Definition.Team
}

// PublishPrompt publishes a revision of the team's prompt; an empty team
// means the only prompt of the ID the actor may act for
// (resolvePromptTeam).
func (s *Store) PublishPrompt(ctx context.Context, id, team string, expected int64, revision int, base PromptBase, requestID string, profile ...PromptProfileAccess) (PromptState, error) {
	if err := validatePromptBase(base); err != nil {
		return PromptState{}, err
	}
	// Resolve the immutable owner, then recheck under locks.
	team, err := resolvePromptTeam(ctx, s.pool, id, team, declaredTeam(base))
	if err != nil {
		return PromptState{}, err
	}
	if base.Definition != nil && base.Definition.Team != team {
		// The YAML definition is another team's: it is no base of this one.
		base = PromptBase{ExpectedFingerprint: base.ExpectedFingerprint, Declared: base.Declared}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return PromptState{}, err
	}
	defer tx.Rollback(ctx)
	proof, err := beginPromptMutation(ctx, tx, id, team, "prompts:publish", base)
	if err != nil {
		return PromptState{}, err
	}
	if proof.scoped && revision < 1 {
		return PromptState{}, ErrPromptDraftOnly
	}
	state, err := readPromptState(ctx, tx, id, team, true)
	if errors.Is(err, ErrPromptNotFound) && expected == 0 && revision == 0 && base.Definition != nil {
		state, err = writePromptRevision(ctx, tx, *base.Definition, 0, base, false, requestID)
		revision = state.CurrentRevision
	} else if err != nil {
		return state, err
	} else if state.Version != expected {
		return state, ErrConflict
	} else {
		state.Version++
	}
	if err != nil {
		return state, err
	}
	previousPublication := state.PublishedRevision
	if state.Team != team || state.Disabled || state.Deleted {
		return state, ErrPromptDisabled
	}
	version, err := promptVersion(ctx, tx, id, team, revision)
	if err != nil {
		return state, err
	}
	if version.Prompt.Disabled {
		return state, ErrPromptDisabled
	}
	access := PromptProfileAccess{}
	if len(profile) > 0 {
		access = profile[0]
	}
	if proof.scoped {
		access.JSONSchema = proof.context.config.Features["prompt_json_schema"]
		if proof.context.config.Features["feature_plan_entitlements"] {
			policy := proof.context.config.EntitlementPolicy()
			access.Entitlements = &policy
		}
		if promptOperatorProtected(proof.context.config, id, team, revision, false) {
			return state, ErrPromptProtected
		}
	}
	if err = promptMutationLicense(ctx, tx, proof, true); err != nil {
		return state, err
	}
	if err = checkPromptProfileAccess(ctx, tx, version.Prompt, access); err != nil {
		return state, err
	}
	if state.BaseFingerprint != base.Fingerprint || version.BaseFingerprint != base.Fingerprint {
		return state, ErrPromptBaseChanged
	}
	state.PublishedRevision = &revision
	_, err = tx.Exec(ctx, `UPDATE gateway_prompt_states SET version=$3,published_revision=$4,updated_at=clock_timestamp() WHERE team=$1 AND id=$2`, team, id, state.Version, revision)
	if err != nil {
		return state, err
	}
	if err = auditPrompt(ctx, tx, state, "prompt.publish", requestID); err != nil {
		return state, err
	}
	if proof.scoped && (previousPublication == nil || *previousPublication != revision) {
		if err = promptAvailabilityChange(ctx, tx, proof, id, requestID); err != nil {
			return state, err
		}
	}
	if previousPublication == nil || *previousPublication != revision {
		previous := 0
		if previousPublication != nil {
			previous = *previousPublication
		}
		if err = recordPromptEvent(ctx, tx, config.PromptPublishedEvent, state, revision, previous, version.Prompt.Name, requestID); err != nil {
			return state, err
		}
	}
	return state, tx.Commit(ctx)
}

// RevertPrompt reverts the team's prompt to its YAML base, or deletes a
// console prompt; an empty team means the only prompt of the ID the actor
// may act for (resolvePromptTeam).
func (s *Store) RevertPrompt(ctx context.Context, id, team string, expected int64, base PromptBase, requestID string) (PromptState, error) {
	if err := validatePromptBase(base); err != nil {
		return PromptState{}, err
	}
	team, err := resolvePromptTeam(ctx, s.pool, id, team, declaredTeam(base))
	if err != nil {
		return PromptState{}, err
	}
	if base.Definition != nil && base.Definition.Team != team {
		// The YAML definition is another team's: this team's prompt is a
		// console prompt, and reverting it deletes it.
		base = PromptBase{ExpectedFingerprint: base.ExpectedFingerprint, Declared: base.Declared}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return PromptState{}, err
	}
	defer tx.Rollback(ctx)
	proof, err := beginPromptMutation(ctx, tx, id, team, "prompts:delete", base)
	if err != nil {
		return PromptState{}, err
	}
	state, err := readPromptState(ctx, tx, id, team, true)
	if err != nil {
		return state, err
	}
	// A prompt live through its labels is published for this
	// gate, and reverting or deleting it removes its labels.
	labeled, err := promptHasLabels(ctx, tx, id, team)
	if err != nil {
		return state, err
	}
	live := state.PublishedRevision != nil || labeled
	if proof.scoped {
		if promptOperatorProtected(proof.context.config, id, team, 0, true) {
			return state, ErrPromptProtected
		}
		if live {
			rights, e := promptDelegatedRights(ctx, tx, proof.context, auditActor(ctx), team)
			if e != nil {
				return state, e
			}
			if !rights["prompts:publish"] {
				return state, ErrPromptDelegationDenied
			}
		}
	}
	if err = promptMutationLicense(ctx, tx, proof, live); err != nil {
		return state, err
	}
	if state.Version != expected {
		return state, ErrConflict
	}
	if labeled {
		if _, err = tx.Exec(ctx, `DELETE FROM gateway_prompt_labels WHERE team_id=$1 AND prompt_id=$2`, team, id); err != nil {
			return state, err
		}
	}
	action := "prompt.delete"
	if base.Definition != nil {
		if base.Definition.Team != state.Team {
			return state, ErrConflict
		}
		state.PublishedRevision = nil
		if _, err = tx.Exec(ctx, `UPDATE gateway_prompt_states SET published_revision=NULL WHERE team=$1 AND id=$2`, team, id); err != nil {
			return state, err
		}
		state, err = writePromptRevision(ctx, tx, *base.Definition, expected, base, false, requestID)
		action = "prompt.revert"
	} else {
		previous := 0
		if state.PublishedRevision != nil {
			previous = *state.PublishedRevision
		}
		state.Version++
		state.Deleted = true
		state.Disabled = true
		state.PublishedRevision = nil
		_, err = tx.Exec(ctx, `UPDATE gateway_prompt_states SET version=$3,disabled=true,deleted=true,published_revision=NULL,updated_at=clock_timestamp() WHERE team=$1 AND id=$2`, team, id, state.Version)
		if err == nil {
			err = recordPromptEvent(ctx, tx, config.PromptDeletedEvent, state, state.CurrentRevision, previous, state.Name, requestID)
		}
	}
	if err != nil {
		return state, err
	}
	if err = auditPrompt(ctx, tx, state, action, requestID); err != nil {
		return state, err
	}
	if proof.scoped {
		if err = promptAvailabilityChange(ctx, tx, proof, id, requestID); err != nil {
			return state, err
		}
	}
	return state, tx.Commit(ctx)
}
