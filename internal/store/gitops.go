package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/m7gtw/gateway/internal/config"
)

// GitOps source of truth. With the file as the source of truth the
// gateway already ignores the console override of every object the YAML
// declares; this apply step deletes those shadowed rows and, only with the
// explicit prune opt-in, the rows that exist only in the database.

// SourceRemoval is one row the apply step deletes. Reason is "shadowed"
// (the YAML declares the object) or "database_only".
type SourceRemoval struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// SourceRemovalError names the row that could not be removed.
type SourceRemovalError struct {
	Removal SourceRemoval
	Err     error
}

func (e *SourceRemovalError) Error() string {
	return fmt.Sprintf("%s %s: %v", e.Removal.Kind, e.Removal.ID, e.Err)
}
func (e *SourceRemovalError) Unwrap() error { return e.Err }

var ErrSourceRemovalMissing = errors.New("row no longer exists")

var sourceOverrideTables = map[string]string{
	"models":             "gateway_model_overrides",
	"providers":          "gateway_provider_overrides",
	"mcp_servers":        "gateway_mcp_overrides",
	"rate_policies":      "gateway_rate_policy_overrides",
	"access_groups":      "gateway_access_group_overrides",
	"guardrails":         "gateway_guardrail_overrides",
	"guardrail_policies": "gateway_guardrail_policy_overrides",
	"agents":             "gateway_agent_overrides",
	"alert_channels":     "gateway_alert_channel_overrides",
	"features":           "gateway_feature_overrides",
}

// ApplySourceOfTruth deletes the reviewed rows in one transaction under the
// global control version: if the version moved since the plan was read,
// nothing is deleted. A removed price book override is recorded as a revert
// to the YAML, keeping the book's history. Every removal is audited.
func (s *Store) ApplySourceOfTruth(ctx context.Context, removals []SourceRemoval, expectedVersion int64, yamlPriceBook []config.ManualPrice, requestID string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var version int64
	if err = tx.QueryRow(ctx, `SELECT version FROM gateway_control_state WHERE id=1 FOR UPDATE`).Scan(&version); err != nil {
		return 0, err
	}
	if version != expectedVersion {
		return version, ErrConflict
	}
	if len(removals) == 0 {
		return version, nil
	}
	version++
	for _, removal := range removals {
		fail := func(err error) (int64, error) {
			return 0, &SourceRemovalError{removal, err}
		}
		if removal.Kind == "price_book" {
			if yamlPriceBook == nil {
				yamlPriceBook = []config.ManualPrice{}
			}
			raw, err := json.Marshal(yamlPriceBook)
			if err != nil {
				return 0, err
			}
			if _, err = tx.Exec(ctx, `INSERT INTO gateway_price_book_revisions(version,actor,request_id,is_override,body) VALUES($1,$2,$3,false,$4)`, version, auditActor(ctx), requestID, raw); err != nil {
				return 0, err
			}
		} else {
			table, ok := sourceOverrideTables[removal.Kind]
			if !ok {
				return fail(fmt.Errorf("unsupported kind"))
			}
			if removal.Reason == "database_only" {
				switch removal.Kind {
				case "models":
					var inUse bool
					if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gateway_managed_keys WHERE deleted_at IS NULL AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now()) AND $1 = ANY(allowed_models)) OR EXISTS(SELECT 1 FROM gateway_team_policy_overrides WHERE $1=ANY(allowed_models))`, removal.ID).Scan(&inUse); err != nil {
						return 0, err
					}
					if inUse {
						return fail(ErrModelInUse)
					}
				case "providers":
					if err := checkQuotaProviderDeletion(ctx, tx, removal.ID); err != nil {
						return fail(err)
					}
				case "access_groups":
					var inUse bool
					if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_managed_keys WHERE $1=ANY(allowed_models) AND deleted_at IS NULL AND revoked_at IS NULL) OR EXISTS(SELECT 1 FROM gateway_team_policy_overrides WHERE $1=ANY(allowed_models))`, config.AccessGroupPrefix+removal.ID).Scan(&inUse); err != nil {
						return 0, err
					}
					if inUse {
						return fail(ErrAccessGroupInUse)
					}
				}
			}
			tag, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE id=$1`, removal.ID)
			if err != nil {
				return 0, err
			}
			if tag.RowsAffected() == 0 {
				return fail(ErrSourceRemovalMissing)
			}
		}
		if _, err = tx.Exec(ctx, `INSERT INTO gateway_control_audit(action,target_id,actor,request_id,version) VALUES($1,$2,$3,$4,$5)`, "source_of_truth."+removal.Reason, removal.Kind+":"+removal.ID, auditActor(ctx), requestID, version); err != nil {
			return 0, err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE gateway_control_state SET version=$1 WHERE id=1`, version); err != nil {
		return 0, err
	}
	return version, tx.Commit(ctx)
}
