package mindlink

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync/atomic"
)

type OwnerAccessAction int

const (
	OwnerAccessRead OwnerAccessAction = iota + 1
	OwnerAccessSend
)

type OwnerConversationAccess struct {
	BusinessID   string
	Kind         string
	State        string
	OwnerIMID    string
	AvatarID     string
	WriteEnabled bool
}

type CacheInvalidator func(appkey, userID, groupID string)

var cacheInvalidator atomic.Pointer[CacheInvalidator]

// SetCacheInvalidator registers a hook invoked after Mindlink direct-SQL mutations
// to users/groupinfos/groupmembers so in-memory IM caches never serve stale entries.
func SetCacheInvalidator(fn CacheInvalidator) {
	if fn == nil {
		cacheInvalidator.Store(nil)
		return
	}
	cacheInvalidator.Store(&fn)
}

func invalidateNativeCache(appkey, userID, groupID string) {
	if fn := cacheInvalidator.Load(); fn != nil && *fn != nil {
		(*fn)(appkey, userID, groupID)
	}
}

// AuthorizeOwnerConversation verifies whether requester is the authenticated owner
// of a Mindlink conversation and permitted to perform the requested native action.
// Outsiders, internal avatar principals, and owner sends to avatar_pair_group or
// disabled conversations are strictly rejected with ErrForbidden.
func (f *NativeFence) AuthorizeOwnerConversation(ctx context.Context, appkey, requester, target string, channelType int32, action OwnerAccessAction) (*OwnerConversationAccess, error) {
	if f == nil || f.db == nil || !f.verified {
		return nil, ErrNotReady
	}
	if ctx == nil || appkey == "" || requester == "" || target == "" || (channelType != 1 && channelType != 2) {
		return nil, ErrInvalidRequest
	}
	// Internal avatar principals can never act as native IM requesters.
	if err := f.Check(ctx, appkey, []string{requester}, nil); err != nil {
		return nil, err
	}
	var access OwnerConversationAccess
	var readEnabled, writeEnabled bool
	var membersJSON []byte
	err := f.db.QueryRowContext(ctx, `SELECT m.conversation_id,m.kind,m.state,m.owner_im_id,b.read_enabled,b.write_enabled,m.members_json
FROM mindlink_conversations m
JOIN mindlink_owner_barriers b ON b.environment=m.environment AND b.tenant_id=m.tenant_id AND b.appkey=m.appkey AND b.owner_id=m.owner_id
WHERE m.appkey=? AND BINARY m.native_target_id=BINARY ? AND m.channel_type=?
AND m.state IN ('active','disabled') AND m.policy_version>0`, appkey, target, channelType).Scan(
		&access.BusinessID, &access.Kind, &access.State, &access.OwnerIMID, &readEnabled, &writeEnabled, &membersJSON,
	)
	if errors.Is(err, sql.ErrNoRows) {
		// Allow direct owner <-> avatar native DM even before a mindlink_conversations row
		// is lazily materialized, matching ordinary private chats.
		if channelType == 1 {
			var principalState, avatarID string
			pErr := f.db.QueryRowContext(ctx, `SELECT p.state,p.avatar_id,b.read_enabled,b.write_enabled
FROM mindlink_principals p
JOIN mindlink_conversations m ON m.environment=p.environment AND m.tenant_id=p.tenant_id AND m.appkey=p.appkey AND m.owner_id=p.owner_id
JOIN mindlink_owner_barriers b ON b.environment=p.environment AND b.tenant_id=p.tenant_id AND b.appkey=p.appkey AND b.owner_id=p.owner_id
WHERE p.native_appkey=? AND BINARY p.native_principal_id=BINARY ? AND BINARY m.owner_im_id=BINARY ?
LIMIT 1`, appkey, target, requester).Scan(&principalState, &avatarID, &readEnabled, &writeEnabled)
			if errors.Is(pErr, sql.ErrNoRows) {
				return nil, ErrForbidden
			}
			if pErr != nil {
				return nil, ErrUnknownResult
			}
			if !readEnabled {
				return nil, ErrForbidden
			}
			if action == OwnerAccessSend && (!writeEnabled || principalState != "active") {
				return nil, ErrForbidden
			}
			return &OwnerConversationAccess{
				Kind:         "owner_avatar_dm",
				State:        principalState,
				OwnerIMID:    requester,
				AvatarID:     avatarID,
				WriteEnabled: writeEnabled,
			}, nil
		}
		return nil, ErrForbidden
	}
	if err != nil {
		return nil, ErrUnknownResult
	}
	access.WriteEnabled = writeEnabled
	if access.OwnerIMID != requester || !readEnabled {
		return nil, ErrForbidden
	}
	if channelType == 2 {
		var member bool
		if err := f.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM groupmembers WHERE app_key=? AND BINARY group_id=BINARY ? AND BINARY member_id=BINARY ?)`, appkey, target, requester).Scan(&member); err != nil {
			return nil, ErrUnknownResult
		}
		if !member {
			return nil, ErrForbidden
		}
	}
	if access.Kind == "owner_avatar_dm" {
		var members []ConversationMember
		if json.Unmarshal(membersJSON, &members) == nil && len(members) == 1 && members[0].PrincipalID == target {
			access.AvatarID = members[0].AvatarID
		}
	}
	if action == OwnerAccessSend {
		if !writeEnabled || access.State != "active" || access.Kind == "avatar_pair_group" {
			return nil, ErrForbidden
		}
		if access.Kind == "owner_avatar_dm" {
			var activeAvatar bool
			if err := f.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mindlink_principals WHERE native_appkey=? AND BINARY native_principal_id=BINARY ? AND state='active')`, appkey, target).Scan(&activeAvatar); err != nil {
				return nil, ErrUnknownResult
			}
			if !activeAvatar {
				return nil, ErrForbidden
			}
		}
	}
	return &access, nil
}

// AuthorizeOwnerPrincipal verifies whether requester is the authenticated owner
// of a Mindlink avatar principal (with read barrier enabled).
func (f *NativeFence) AuthorizeOwnerPrincipal(ctx context.Context, appkey, requester, principalID string) error {
	if f == nil || f.db == nil || !f.verified {
		return ErrNotReady
	}
	if ctx == nil || appkey == "" || requester == "" || principalID == "" {
		return ErrInvalidRequest
	}
	if err := f.Check(ctx, appkey, []string{requester}, nil); err != nil {
		return err
	}
	var allowed bool
	err := f.db.QueryRowContext(ctx, `SELECT EXISTS(
SELECT 1 FROM mindlink_principals p
JOIN mindlink_conversations m ON m.environment=p.environment AND m.tenant_id=p.tenant_id AND m.appkey=p.appkey AND m.owner_id=p.owner_id
JOIN mindlink_owner_barriers b ON b.environment=p.environment AND b.tenant_id=p.tenant_id AND b.appkey=p.appkey AND b.owner_id=p.owner_id
WHERE p.native_appkey=? AND BINARY p.native_principal_id=BINARY ? AND BINARY m.owner_im_id=BINARY ? AND b.read_enabled)`,
		appkey, principalID, requester).Scan(&allowed)
	if err != nil {
		return ErrUnknownResult
	}
	if !allowed {
		return ErrForbidden
	}
	return nil
}

// CheckOwnerMessageIdentities ensures that any internal Mindlink user/group IDs
// nested inside a message payload (mentions, quotes, merged msgs) belong strictly
// to the same owner's authorized conversation scope — never a foreign account.
func (f *NativeFence) CheckOwnerMessageIdentities(ctx context.Context, appkey, owner, target string, channelType int32, users, groups []string) error {
	if f == nil || f.db == nil || !f.verified {
		return ErrNotReady
	}
	if ctx == nil || appkey == "" || owner == "" {
		return ErrInvalidRequest
	}
	allowedUsers := map[string]bool{owner: true}
	allowedGroups := map[string]bool{}
	if channelType == 1 && target != "" {
		allowedUsers[target] = true
	} else if channelType == 2 && target != "" {
		allowedGroups[target] = true
		rows, err := f.db.QueryContext(ctx, `SELECT DISTINCT p.native_principal_id
FROM mindlink_conversations m
JOIN mindlink_principals p ON p.environment=m.environment AND p.tenant_id=m.tenant_id AND p.appkey=m.appkey AND p.owner_id=m.owner_id
WHERE m.appkey=? AND BINARY m.owner_im_id=BINARY ? AND BINARY m.native_target_id=BINARY ? AND m.channel_type=2`, appkey, owner, target)
		if err != nil {
			return ErrUnknownResult
		}
		defer rows.Close()
		for rows.Next() {
			var pid string
			if rows.Scan(&pid) != nil {
				return ErrUnknownResult
			}
			if pid != "" {
				allowedUsers[pid] = true
			}
		}
		if rows.Err() != nil {
			return ErrUnknownResult
		}
	}
	var foreignUsers, foreignGroups []string
	for _, u := range users {
		if u != "" && !allowedUsers[u] {
			foreignUsers = append(foreignUsers, u)
		}
	}
	for _, g := range groups {
		if g != "" && !allowedGroups[g] {
			foreignGroups = append(foreignGroups, g)
		}
	}
	if len(foreignUsers) == 0 && len(foreignGroups) == 0 {
		return nil
	}
	return f.Check(ctx, appkey, foreignUsers, foreignGroups)
}
