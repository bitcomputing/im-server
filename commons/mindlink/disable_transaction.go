package mindlink

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

// The HTTP caller checks the business retirement source before this restrictive
// transaction; the current IM owner/principal authority is locked again below.
func (v *Verifier) transactPrincipalDisable(ctx context.Context, db *sql.DB, auth *Authorization) (*MutationResult, error) {
	body, err := v.ParsePrincipalDisable(auth)
	if err != nil {
		return nil, err
	}
	var generation, policy int64
	var absent bool
	var invalidatedGroupIDs []string
	res, err := v.Transact(ctx, db, auth, func(tx *sql.Tx, c Claims, replayed bool) error {
		var lifecycle *principalLifecycle
		if auth.retirementVerified {
			var err error
			lifecycle, err = lockPrincipalLifecycle(ctx, tx, c, body.AvatarID, !replayed)
			if err != nil {
				return err
			}
			if !replayed && lifecycle.state == "retired" {
				return ErrPrincipalDisabled
			}
		}
		if replayed {
			var raw []byte
			if err := tx.QueryRowContext(ctx, `SELECT result_json FROM mindlink_operations WHERE issuer=? AND operation_id=?`, c.Issuer, c.OperationID).Scan(&raw); err != nil {
				return ErrUnknownResult
			}
			if err := v.validateDisableResult(raw, c); err != nil {
				return err
			}
			var result OperationResult
			if json.Unmarshal(raw, &result) != nil || result.State != "ready" {
				return ErrUnknownResult
			}
			if lifecycle != nil && lifecycle.state == "retired" && lifecycle.absent {
				query := c
				query.ExpectedPolicyVersion = c.DesiredPolicyVersion
				return authorizeRetirementOperationRead(ctx, tx, query, c)
			}
		}
		var readable, writable bool
		err := tx.QueryRowContext(ctx, `SELECT read_enabled,write_enabled FROM mindlink_owner_barriers WHERE environment=? AND tenant_id=? AND appkey=? AND owner_id=? FOR UPDATE`, c.Environment, c.TenantID, c.AppKey, c.OwnerID).Scan(&readable, &writable)
		missingOwner := errors.Is(err, sql.ErrNoRows)
		if missingOwner && (!auth.retirementVerified || replayed) {
			return ErrNotReady
		}
		if err != nil && !missingOwner {
			return ErrUnknownResult
		}
		if !missingOwner && (replayed && !readable || !replayed && !writable) {
			return ErrForbidden
		}
		principal, err := lockPolicyPrincipal(ctx, tx, c)
		if err != nil {
			if !auth.retirementVerified || replayed || !errors.Is(err, ErrNotReady) {
				return err
			}
			if !lifecycle.fresh {
				return ErrNotReady
			}
			if err := assertPrincipalProjectionAbsent(ctx, tx, c, body.AvatarID); err != nil {
				return err
			}
			absent = true
			return nil
		}
		if missingOwner {
			return ErrNotReady
		}
		if principal.avatar != body.AvatarID {
			return ErrScopeMismatch
		}
		if replayed {
			return nil
		}
		if principal.state == "disabled" {
			return ErrPrincipalDisabled
		}
		if principal.policy != body.ExpectedPolicyVersion && (!auth.retirementVerified || principal.policy > body.ExpectedPolicyVersion) || body.TargetAvatarGeneration < principal.generation {
			return ErrStalePolicy
		}
		generation, policy = principal.generation, principal.policy
		return nil
	}, func(tx *sql.Tx) (json.RawMessage, error) {
		c := auth.claims
		if !absent {
			updated, err := tx.ExecContext(ctx, `UPDATE mindlink_principals SET state='disabled',avatar_generation=?,policy_version=? WHERE appkey=? AND principal_id=? AND environment=? AND tenant_id=? AND owner_id=? AND avatar_id=? AND state='active' AND avatar_generation=? AND policy_version=?`, body.TargetAvatarGeneration, body.DesiredPolicyVersion, c.AppKey, body.PrincipalID, c.Environment, c.TenantID, c.OwnerID, body.AvatarID, generation, policy)
			if err != nil {
				return nil, ErrUnknownResult
			}
			if rows, err := updated.RowsAffected(); err != nil || rows != 1 {
				return nil, ErrUnknownResult
			}
		}
		if auth.retirementVerified {
			if err := retirePrincipalLifecycle(ctx, tx, c, body, absent); err != nil {
				return nil, err
			}
			// Collect affected groups before removing membership so caches can be evicted after commit.
			if gRows, gErr := tx.QueryContext(ctx, `SELECT group_id FROM groupmembers WHERE app_key=? AND member_id=?`, c.AppKey, body.PrincipalID); gErr == nil {
				for gRows.Next() {
					var gid string
					if gRows.Scan(&gid) == nil && gid != "" {
						invalidatedGroupIDs = append(invalidatedGroupIDs, gid)
					}
				}
				gRows.Close()
			}
			// Retired pair conversations keep their history, but not active membership.
			if _, err := tx.ExecContext(ctx, `DELETE FROM groupmembers WHERE app_key=? AND member_id=?`, c.AppKey, body.PrincipalID); err != nil {
				return nil, ErrUnknownResult
			}
			// Remove the retired avatar from active mindlink_group members_json immediately so
			// other members and the owner can keep messaging the group before conversation.ensure runs.
			if !absent {
				var groupConvID string
				var membersRaw []byte
				err := tx.QueryRowContext(ctx, `SELECT conversation_id,members_json FROM mindlink_conversations WHERE environment=? AND tenant_id=? AND appkey=? AND owner_id=? AND kind='mindlink_group' AND state='active' FOR UPDATE`, c.Environment, c.TenantID, c.AppKey, c.OwnerID).Scan(&groupConvID, &membersRaw)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return nil, ErrUnknownResult
				}
				if err == nil && groupConvID != "" {
					var members []ConversationMember
					if json.Unmarshal(membersRaw, &members) == nil {
						kept := make([]ConversationMember, 0, len(members))
						removed := false
						for _, m := range members {
							if m.PrincipalID == body.PrincipalID || m.AvatarID == body.AvatarID {
								removed = true
								continue
							}
							kept = append(kept, m)
						}
						if removed {
							updatedMembers, merr := json.Marshal(kept)
							if merr != nil {
								return nil, ErrUnknownResult
							}
							if _, uerr := tx.ExecContext(ctx, `UPDATE mindlink_conversations SET members_json=? WHERE appkey=? AND conversation_id=?`, updatedMembers, c.AppKey, groupConvID); uerr != nil {
								return nil, ErrUnknownResult
							}
						}
					}
				}
			}
		}
		desired, err := json.Marshal(PrincipalDisabledState{"disabled", body.AvatarID, body.PrincipalID, body.TargetAvatarGeneration})
		if err != nil {
			return nil, ErrUnknownResult
		}
		return v.principalReceipt(ctx, tx, c, body.TargetAvatarGeneration, desired)
	})
	if err == nil && res != nil {
		invalidateNativeCache(auth.claims.AppKey, body.PrincipalID, "")
		for _, gid := range invalidatedGroupIDs {
			invalidateNativeCache(auth.claims.AppKey, "", gid)
		}
	}
	return res, err
}

func (v *Verifier) principalReceipt(ctx context.Context, tx *sql.Tx, c Claims, generation int64, desired json.RawMessage) (json.RawMessage, error) {
	return v.operationReceipt(ctx, tx, c, generation, desired)
}

func (v *Verifier) operationReceipt(ctx context.Context, tx *sql.Tx, c Claims, generation int64, desired json.RawMessage) (json.RawMessage, error) {
	var created string
	if err := tx.QueryRowContext(ctx, "SELECT DATE_FORMAT(created_time,'%Y-%m-%d %H:%i:%s.%f') FROM mindlink_operations WHERE issuer=? AND operation_id=?", c.Issuer, c.OperationID).Scan(&created); err != nil {
		return nil, ErrUnknownResult
	}
	accepted, err := time.Parse("2006-01-02 15:04:05.999999", created)
	if err != nil {
		return nil, ErrUnknownResult
	}
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, ErrUnknownResult
	}
	commitVersion := hex.EncodeToString(token[:])
	committed := time.Now().UTC().Format(ReceiptTimeFormat)
	raw, err := json.Marshal(OperationResult{
		OperationID: c.OperationID, OperationType: c.OperationType, RequestID: c.RequestID, RequestDigest: c.RequestDigest,
		Environment: c.Environment, TenantID: c.TenantID, AppKey: c.AppKey, OwnerID: c.OwnerID, TargetID: c.TargetID,
		ActorKind: c.ActorKind, ActorID: c.ActorID, AvatarGeneration: c.AvatarGeneration,
		ExpectedPolicyVersion: c.ExpectedPolicyVersion, DesiredPolicyVersion: c.DesiredPolicyVersion,
		DesiredState: desired, State: "ready", EffectivePolicyVersion: &c.DesiredPolicyVersion, EffectiveAvatarGeneration: &generation,
		CommitVersion: &commitVersion, AcceptedAt: accepted.Format(ReceiptTimeFormat), CommittedAt: &committed,
	})
	if err != nil || v.validateOperationResult(raw, c) != nil {
		return nil, ErrUnknownResult
	}
	return raw, nil
}
