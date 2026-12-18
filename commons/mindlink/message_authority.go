package mindlink

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"im-server/commons/pbdefines/pbobjs"
)

type messageAuthority struct {
	native     MessageNativeBinding
	recipients []string
	mentions   []*pbobjs.UserInfo
	mentionAll bool
	kind       string
	business   *pbobjs.ConversationBusiness
}

func authorizeMessage(ctx context.Context, tx *sql.Tx, c Claims, b *MessageSendRequest, reading bool) (*messageAuthority, error) {
	var read, write bool
	err := tx.QueryRowContext(ctx, `SELECT read_enabled,write_enabled FROM mindlink_owner_barriers WHERE environment=? AND tenant_id=? AND appkey=? AND owner_id=? FOR UPDATE`, c.Environment, c.TenantID, c.AppKey, c.OwnerID).Scan(&read, &write)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotReady
	}
	if err != nil {
		return nil, ErrUnknownResult
	}
	if reading && !read || !reading && !write {
		return nil, ErrForbidden
	}
	if !reading && b != nil && b.ReplyTo != nil && !read {
		return nil, ErrForbidden
	}
	if b != nil && len(b.DirectDM) != 0 {
		p, native, err := directDMPolicy(ctx, tx, c, b.DirectDM, !reading)
		if err != nil {
			return nil, err
		}
		if !reading {
			if err := authorizeMessageAppAndSender(ctx, tx, c.AppKey, native.SenderPrincipalID); err != nil {
				return nil, err
			}
			if err := authorizeNativeDM(ctx, tx, c.AppKey, native); err != nil {
				return nil, err
			}
		}
		recipients := []string{p.ownerIM, p.native}
		sort.Strings(recipients)
		biz := &pbobjs.ConversationBusiness{
			Type:       p.kind,
			BusinessId: c.TargetID,
			ReadOnly:   false,
		}
		if c.ActorID != "" {
			biz.AvatarIds = []string{c.ActorID}
		}
		return &messageAuthority{kind: p.kind, native: native, recipients: recipients, business: biz}, nil
	}
	p, err := lockPolicyConversation(ctx, tx, c)
	if err != nil {
		return nil, err
	}
	if p.state != "active" {
		return nil, ErrForbidden
	}
	if p.policy != c.ExpectedPolicyVersion || p.policy != c.DesiredPolicyVersion {
		return nil, ErrStalePolicy
	}
	if c.OperationType == OperationStationStopped && p.kind != "mindlink_group" {
		return nil, ErrForbidden
	}
	var raw []byte
	if err = tx.QueryRowContext(ctx, `SELECT members_json FROM mindlink_conversations WHERE appkey=? AND conversation_id=? FOR UPDATE`, c.AppKey, c.TargetID).Scan(&raw); err != nil {
		return nil, ErrUnknownResult
	}
	var members []ConversationMember
	if json.Unmarshal(raw, &members) != nil || members == nil || len(members) > 1000 {
		return nil, ErrNotReady
	}
	biz := &pbobjs.ConversationBusiness{
		Type:       p.kind,
		BusinessId: c.TargetID,
		ReadOnly:   p.kind == "avatar_pair_group",
	}
	if p.kind != "mindlink_group" {
		for _, m := range members {
			if m.AvatarID != "" {
				biz.AvatarIds = append(biz.AvatarIds, m.AvatarID)
			}
		}
	}
	a := &messageAuthority{kind: p.kind, recipients: []string{p.ownerIM}, business: biz}
	byAvatar := make(map[string]string, len(members))
	byPrincipal := make(map[string]bool, len(members))
	for i, m := range members {
		if m.AvatarID == "" || i > 0 && members[i-1].AvatarID >= m.AvatarID || byPrincipal[m.PrincipalID] || m.PrincipalID == p.ownerIM {
			return nil, ErrNotReady
		}
		byPrincipal[m.PrincipalID] = true
		memberClaims := c
		memberClaims.TargetID = m.PrincipalID
		principal, err := lockPolicyPrincipal(ctx, tx, memberClaims)
		if err != nil {
			return nil, err
		}
		if principal.state != "active" {
			return nil, ErrPrincipalDisabled
		}
		if principal.avatar != m.AvatarID || principal.generation != m.Generation || principal.policy != m.PolicyVersion {
			return nil, ErrStalePolicy
		}
		var id string
		var userType int
		if err = tx.QueryRowContext(ctx, `SELECT user_id,user_type FROM users WHERE app_key=? AND user_id=? FOR UPDATE`, c.AppKey, m.PrincipalID).Scan(&id, &userType); err != nil || id != m.PrincipalID || userType != 1 {
			return nil, ErrNotReady
		}
		byAvatar[m.AvatarID] = m.PrincipalID
		a.recipients = append(a.recipients, m.PrincipalID)
		if c.ActorKind == "avatar" && c.ActorID == m.AvatarID {
			if c.AvatarGeneration != m.Generation {
				return nil, ErrStalePolicy
			}
			a.native.SenderPrincipalID = m.PrincipalID
		}
	}
	var owner string
	if err = tx.QueryRowContext(ctx, `SELECT user_id FROM users WHERE app_key=? AND user_id=? FOR UPDATE`, c.AppKey, p.ownerIM).Scan(&owner); err != nil || owner != p.ownerIM {
		return nil, ErrNotReady
	}
	if c.ActorKind == "owner" {
		a.native.SenderPrincipalID = p.ownerIM
	}
	if a.native.SenderPrincipalID == "" {
		return nil, ErrForbidden
	}
	if !reading {
		if err := authorizeMessageAppAndSender(ctx, tx, c.AppKey, a.native.SenderPrincipalID); err != nil {
			return nil, err
		}
	}
	switch p.kind {
	case "owner_avatar_dm":
		if len(members) != 1 || members[0].PrincipalID != p.native {
			return nil, ErrNotReady
		}
		a.native.ChannelType = 1
		a.native.TargetPrincipalID = p.native
		if c.ActorKind == "avatar" {
			a.native.TargetPrincipalID = p.ownerIM
		}
		a.native.ConversationID = min(p.ownerIM, p.native) + ":" + max(p.ownerIM, p.native)
		if !reading {
			if err := authorizeNativeDM(ctx, tx, c.AppKey, a.native); err != nil {
				return nil, err
			}
		}
	case "avatar_pair_group", "mindlink_group":
		if p.kind == "avatar_pair_group" {
			if len(members) != 2 {
				return nil, ErrNotReady
			}
			if !reading && c.ActorKind == "owner" {
				return nil, ErrForbidden
			}
		}
		a.native.ChannelType = 2
		a.native.ConversationID = p.native
		a.native.TargetPrincipalID = p.native
		var group string
		var groupMute int
		if err = tx.QueryRowContext(ctx, `SELECT group_id,is_mute FROM groupinfos WHERE app_key=? AND group_id=? FOR UPDATE`, c.AppKey, p.native).Scan(&group, &groupMute); err != nil || group != p.native {
			return nil, ErrNotReady
		}
		rows, err := tx.QueryContext(ctx, `SELECT member_id,is_mute,is_allow,mute_end_at FROM groupmembers WHERE app_key=? AND group_id=? ORDER BY member_id FOR UPDATE`, c.AppKey, p.native)
		if err != nil {
			return nil, ErrUnknownResult
		}
		actual := map[string]bool{}
		for rows.Next() {
			var id string
			var muted, allowed int
			var muteUntil int64
			if err = rows.Scan(&id, &muted, &allowed, &muteUntil); err != nil {
				rows.Close()
				return nil, ErrUnknownResult
			}
			// The signed station event uses the read-only owner only as a native anchor.
			if !reading && c.OperationType != OperationStationStopped && id == a.native.SenderPrincipalID &&
				(muted > 0 && (muteUntil <= 0 || muteUntil > time.Now().UnixMilli()) || groupMute > 0 && allowed <= 0) {
				rows.Close()
				return nil, ErrForbidden
			}
			actual[id] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, ErrUnknownResult
		}
		if len(actual) != len(a.recipients) {
			return nil, ErrNotReady
		}
		for _, id := range a.recipients {
			if !actual[id] {
				return nil, ErrNotReady
			}
		}
	default:
		return nil, ErrNotReady
	}
	if !validMessageNativeBinding(a.native) {
		return nil, ErrNotReady
	}
	if b != nil {
		if b.MentionAll {
			if a.kind != "mindlink_group" || a.native.ChannelType != 2 {
				return nil, ErrForbidden
			}
			a.mentionAll = true
		}
		for _, avatar := range b.Mentions {
			id, ok := byAvatar[avatar]
			if !ok {
				return nil, ErrForbidden
			}
			a.mentions = append(a.mentions, &pbobjs.UserInfo{UserId: id})
		}
	}
	sort.Strings(a.recipients)
	return a, nil
}

func authorizeNativeDM(ctx context.Context, tx *sql.Tx, app string, native MessageNativeBinding) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT block_user_id FROM blocks WHERE app_key=? AND user_id=? AND block_user_id=? FOR SHARE`, app, native.TargetPrincipalID, native.SenderPrincipalID).Scan(&id)
	if err == nil {
		return ErrForbidden
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ErrUnknownResult
	}
	// Spec §六: Avatars are internal to the owner's account and never have friendrels rows;
	// skip app-level msg_friend_check (consistent with native SendPrivateMsg for Mindlink DMs).
	return nil
}

func authorizeMessageAppAndSender(ctx context.Context, tx *sql.Tx, appKey, sender string) error {
	var app string
	var status int
	err := tx.QueryRowContext(ctx, `SELECT app_key,app_status FROM apps WHERE app_key=? FOR SHARE`, appKey).Scan(&app, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotReady
	}
	if err != nil {
		return ErrUnknownResult
	}
	if app != appKey || status != 0 {
		return ErrForbidden
	}
	var until int64
	err = tx.QueryRowContext(ctx, `SELECT end_time FROM banusers WHERE app_key=? AND user_id=? AND scope_key='default' FOR SHARE`, appKey, sender).Scan(&until)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ErrUnknownResult
	}
	if err == nil && (until == 0 || until > time.Now().UnixMilli()) {
		return ErrForbidden
	}
	return nil
}

// The signed binding names both native identities. Resolve both against the
// same managed account. The owner's existing Mindlink group supplies the
// owner identity even when the private conversation projection is absent.
func directDMPolicy(ctx context.Context, tx *sql.Tx, c Claims, ids []string, sending bool) (*policyConversation, MessageNativeBinding, error) {
	var native MessageNativeBinding
	if c.ActorKind != "avatar" || len(ids) != 2 || ids[0] == ids[1] {
		return nil, native, ErrForbidden
	}
	senderClaims := c
	senderClaims.TargetID = ids[0]
	principal, err := lockPolicyPrincipal(ctx, tx, senderClaims)
	if err != nil {
		return nil, native, err
	}
	if principal.avatar != c.ActorID {
		return nil, native, ErrForbidden
	}
	if sending && (principal.state != "active" || principal.generation != c.AvatarGeneration) {
		return nil, native, ErrStalePolicy
	}
	var owner string
	err = tx.QueryRowContext(ctx, `SELECT owner_im_id FROM mindlink_conversations WHERE environment=? AND tenant_id=? AND appkey=? AND owner_id=? AND kind='mindlink_group' AND BINARY owner_im_id=BINARY ? LIMIT 1 FOR SHARE`, c.Environment, c.TenantID, c.AppKey, c.OwnerID, ids[1]).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, native, ErrForbidden
	}
	if err != nil {
		return nil, native, ErrUnknownResult
	}
	if sending {
		var registered int
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE app_key=? AND ((BINARY user_id=BINARY ? AND user_type=1) OR BINARY user_id=BINARY ?)`, c.AppKey, ids[0], owner).Scan(&registered)
		if err != nil {
			return nil, native, ErrUnknownResult
		}
		if registered != 2 {
			return nil, native, ErrNotReady
		}
	}
	native = MessageNativeBinding{ChannelType: 1, SenderPrincipalID: ids[0], TargetPrincipalID: owner, ConversationID: min(ids[0], owner) + ":" + max(ids[0], owner)}
	if !validMessageNativeBinding(native) {
		return nil, native, ErrInvalidRequest
	}
	return &policyConversation{kind: "owner_avatar_dm", native: ids[0], ownerIM: owner}, native, nil
}

func committedMessagePolicy(ctx context.Context, tx *sql.Tx, c Claims, body []byte, native MessageNativeBinding) (*policyConversation, error) {
	if c.OperationType == OperationMessageSend {
		var b MessageSendRequest
		if json.Unmarshal(body, &b) != nil {
			return nil, ErrUnknownResult
		}
		if len(b.DirectDM) != 0 {
			policy, expected, err := directDMPolicy(ctx, tx, c, b.DirectDM, false)
			if err != nil {
				return nil, err
			}
			if native != expected {
				return nil, ErrRequestConflict
			}
			return policy, nil
		}
	}
	return lockPolicyConversation(ctx, tx, c)
}
