package services

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"im-server/commons/errs"
	"im-server/services/conversation/storages/dbs"
	"im-server/services/conversation/storages/models"
	"math"
	"slices"
	"sort"

	"google.golang.org/protobuf/proto"
	"gorm.io/gorm"
	"im-server/commons/bases"
	"im-server/commons/dbcommons"
	"im-server/commons/mindlink"
	"im-server/commons/pbdefines/pbobjs"
	"im-server/services/commonservices"
	"im-server/services/commonservices/msgdefines"
	"time"
)

// Both queries share one snapshot so a readiness/permission change cannot mix
// one account's classification with another snapshot's message previews.
func ownerListRows(ctx context.Context, target string, kinds ...string) ([]*pbobjs.Conversation, bool, error) {
	app, owner := bases.GetAppKeyFromCtx(ctx), bases.GetRequesterIdFromCtx(ctx)
	if app == "" || owner == "" {
		return nil, false, errors.New("missing owner list identity")
	}
	const scope = " FROM mindlink_conversations m JOIN mindlink_owner_barriers b ON b.environment=m.environment AND b.tenant_id=m.tenant_id AND b.appkey=m.appkey AND b.owner_id=m.owner_id "
	const allowed = " WHERE m.appkey=? AND BINARY m.owner_im_id=BINARY ? AND b.read_enabled "
	var result []*pbobjs.Conversation
	var ready bool
	err := dbcommons.GetDb().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Raw("SELECT EXISTS(SELECT 1"+scope+allowed+")", app, owner).Scan(&ready).Error; err != nil || !ready {
			return err
		}
		var principalRows []struct {
			PrincipalID string `gorm:"column:native_principal_id"`
			State       string `gorm:"column:state"`
			Nickname    string `gorm:"column:nickname"`
		}
		if err := tx.Raw("SELECT DISTINCT p.native_principal_id, p.state, COALESCE(u.nickname, '') AS nickname"+scope+" JOIN mindlink_principals p ON p.environment=m.environment AND p.tenant_id=m.tenant_id AND p.appkey=m.appkey AND p.owner_id=m.owner_id LEFT JOIN users u ON u.app_key=p.native_appkey AND BINARY u.user_id=BINARY p.native_principal_id"+allowed, app, owner).Scan(&principalRows).Error; err != nil {
			return err
		}
		retired := make(map[string]bool, len(principalRows))
		principalNames := make(map[string]string, len(principalRows))
		for _, pr := range principalRows {
			if pr.State == "disabled" {
				retired[pr.PrincipalID] = true
			}
			if pr.Nickname != "" {
				principalNames[pr.PrincipalID] = pr.Nickname
			}
		}
		filter := ""
		args := []any{app, owner}
		if target != "" {
			filter = " AND BINARY m.native_target_id=BINARY ?"
			args = append(args, target)
		}
		if len(kinds) > 0 {
			filter += " AND m.kind IN ?"
			args = append(args, kinds)
		}
		rows, err := tx.Raw(`SELECT m.kind,m.conversation_id,m.members_json,m.state,b.write_enabled,m.native_target_id,m.channel_type,
COALESCE(c.sort_time,0),COALESCE(c.sync_time,0),COALESCE(c.is_top,FALSE),COALESCE(c.top_updated_time,0),COALESCE(c.undisturb_type,0),
COALESCE(c.latest_unread_msg_index,0),COALESCE(c.latest_read_msg_index,0),COALESCE(c.unread_tag,FALSE),COALESCE(c.latest_read_msg_time,0),
COALESCE(c.latest_msg_id <> '',FALSE)`+scope+
			` LEFT JOIN conversations c ON c.app_key=m.native_appkey AND BINARY c.user_id=BINARY m.owner_im_id AND BINARY c.target_id=BINARY m.native_target_id AND c.channel_type=m.channel_type AND c.sub_channel=''`+allowed+
			` AND COALESCE(c.is_deleted,0)=0 AND m.state IN ('active','disabled')
AND (m.kind='owner_avatar_dm' OR (c.id IS NOT NULL AND EXISTS (SELECT 1 FROM groupmembers g WHERE g.app_key=c.app_key AND BINARY g.group_id=BINARY c.target_id AND BINARY g.member_id=BINARY c.user_id)))`+filter, args...).Rows()
		if err != nil {
			return err
		}
		defer rows.Close()
		seenDM := make(map[string]bool)
		dmHasMessage := make(map[string]bool)
		for rows.Next() {
			b := &pbobjs.ConversationBusiness{}
			r := &pbobjs.Conversation{UserId: owner, Business: b}
			var members []byte
			var state string
			var writeEnabled, hasMessage bool
			if err := rows.Scan(&b.Type, &b.BusinessId, &members, &state, &writeEnabled, &r.TargetId, &r.ChannelType, &r.SortTime, &r.SyncTime, &r.IsTop, &r.TopUpdatedTime, &r.UndisturbType, &r.LatestUnreadIndex, &r.LatestReadIndex, &r.UnreadTag, &r.LatestReadMsgTime, &hasMessage); err != nil {
				return err
			}
			b.ReadOnly = !writeEnabled || state == "disabled" || b.Type == "avatar_pair_group"
			if b.Type != "mindlink_group" {
				var roster []mindlink.ConversationMember
				if err := json.Unmarshal(members, &roster); err != nil {
					return err
				}
				for _, m := range roster {
					if m.AvatarID == "" {
						return errors.New("missing mapped avatar")
					}
					b.AvatarIds = append(b.AvatarIds, m.AvatarID)
					if retired[m.PrincipalID] {
						b.ReadOnly = true
					}
				}
				if !(b.Type == "owner_avatar_dm" && len(roster) == 1 && r.ChannelType == pbobjs.ChannelType_Private || b.Type == "avatar_pair_group" && len(roster) == 2 && roster[0].AvatarID != roster[1].AvatarID && r.ChannelType == pbobjs.ChannelType_Group) {
					return errors.New("invalid mapped conversation")
				}
				if b.Type == "owner_avatar_dm" {
					seenDM[r.TargetId] = true
					dmHasMessage[r.TargetId] = hasMessage
					if nick := principalNames[r.TargetId]; nick != "" {
						r.TargetUserInfo = &pbobjs.UserInfo{UserId: r.TargetId, Nickname: nick}
					}
				} else if b.Type == "avatar_pair_group" {
					n0, n1 := principalNames[roster[0].PrincipalID], principalNames[roster[1].PrincipalID]
					if n0 != "" && n1 != "" {
						r.GroupInfo = &pbobjs.GroupInfo{GroupId: r.TargetId, GroupName: n0 + " ↔ " + n1}
					}
				}
			}
			r.UnreadCount = max(0, r.LatestUnreadIndex-r.LatestReadIndex)
			result = append(result, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		// Include direct native owner <-> avatar DMs that already have a conversations row
		// even before mindlink_conversations has finished async reconciliation.
		if len(kinds) == 0 || slices.Contains(kinds, "owner_avatar_dm") {
			dmFilter := ""
			dmArgs := []any{owner, app, owner}
			if target != "" {
				dmFilter = " AND BINARY p.native_principal_id=BINARY ?"
				dmArgs = append(dmArgs, target)
			}
			dmRows, err := tx.Raw(`SELECT p.avatar_id,p.state,b.write_enabled,c.target_id,c.channel_type,c.sort_time,c.sync_time,c.is_top,c.top_updated_time,c.undisturb_type,c.latest_unread_msg_index,c.latest_read_msg_index,c.unread_tag,c.latest_read_msg_time,COALESCE(c.latest_msg_id <> '',FALSE)
FROM mindlink_principals p
JOIN mindlink_owner_barriers b ON b.environment=p.environment AND b.tenant_id=p.tenant_id AND b.appkey=p.appkey AND b.owner_id=p.owner_id
JOIN conversations c ON c.app_key=p.native_appkey AND BINARY c.user_id=BINARY ? AND BINARY c.target_id=BINARY p.native_principal_id AND c.channel_type=1 AND c.sub_channel='' AND c.is_deleted=0
WHERE p.native_appkey=? AND b.read_enabled
AND EXISTS(SELECT 1 FROM mindlink_conversations m WHERE m.environment=p.environment AND m.tenant_id=p.tenant_id AND m.appkey=p.appkey AND m.owner_id=p.owner_id AND BINARY m.owner_im_id=BINARY ?)`+dmFilter, dmArgs...).Rows()
			if err != nil {
				return err
			}
			defer dmRows.Close()
			for dmRows.Next() {
				var avatarID, state string
				var writeEnabled, hasMessage bool
				r := &pbobjs.Conversation{UserId: owner}
				if err := dmRows.Scan(&avatarID, &state, &writeEnabled, &r.TargetId, &r.ChannelType, &r.SortTime, &r.SyncTime, &r.IsTop, &r.TopUpdatedTime, &r.UndisturbType, &r.LatestUnreadIndex, &r.LatestReadIndex, &r.UnreadTag, &r.LatestReadMsgTime, &hasMessage); err != nil {
					return err
				}
				if seenDM[r.TargetId] {
					continue
				}
				seenDM[r.TargetId] = true
				dmHasMessage[r.TargetId] = hasMessage
				r.Business = &pbobjs.ConversationBusiness{
					Type:      "owner_avatar_dm",
					AvatarIds: []string{avatarID},
					ReadOnly:  !writeEnabled || state != "active",
				}
				if nick := principalNames[r.TargetId]; nick != "" {
					r.TargetUserInfo = &pbobjs.UserInfo{UserId: r.TargetId, Nickname: nick}
				}
				r.UnreadCount = max(0, r.LatestUnreadIndex-r.LatestReadIndex)
				result = append(result, r)
			}
			if err := dmRows.Err(); err != nil {
				return err
			}
			if err := dmRows.Close(); err != nil {
				return err
			}
		}
		visible := result[:0]
		for _, r := range result {
			last, err := (dbs.SeenDao{DB: tx}).LatestPreview(app, owner, r.TargetId, "", r.ChannelType)
			if err != nil {
				return err
			}
			// Older admissions left empty inbox rows. Keep a single-target
			// lookup available when opening the chat from an avatar card.
			if target == "" && r.Business.Type == "owner_avatar_dm" && !dmHasMessage[r.TargetId] && last.MsgId == "" {
				continue
			}
			visible = append(visible, r)
			if last.MsgId == "" {
				continue
			}
			msg := &pbobjs.DownMsg{}
			if err = proto.Unmarshal(last.MsgBody, msg); err != nil {
				return err
			}
			if msg.MsgId != last.MsgId || msg.MsgSeqNo != last.MsgSeqNo || msg.ChannelType != r.ChannelType || msg.SubChannel != "" {
				return errors.New("inconsistent native history preview")
			}
			msg.IsSend = msg.SenderId == owner
			msg.TargetId = r.TargetId
			if msg.TargetUserInfo == nil {
				if nick := principalNames[msg.SenderId]; nick != "" {
					msg.TargetUserInfo = &pbobjs.UserInfo{UserId: msg.SenderId, Nickname: nick}
				}
			}
			r.Msg = msg
			if r.Business.Type == "owner_avatar_dm" && !dmHasMessage[r.TargetId] {
				// Native sends can commit history before the async inbox write.
				r.SortTime, r.SyncTime = msg.MsgTime, max(r.SyncTime, msg.MsgTime)
			}
		}
		result = visible
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return result, ready, err
}

type ownerListKey struct {
	Time    int64
	Target  string
	Channel pbobjs.ChannelType
	Sub     string
}

func pageOwnerList(ctx context.Context, view *UserConversations, visible map[string]bool, internal []*pbobjs.Conversation, req *pbobjs.QryConversationsReq) (errs.IMErrorCode, *pbobjs.QryConversationsResp) {
	var after ownerListKey
	if req.OwnerListCursor != "" && (len(req.OwnerListCursor) > 1024 || json.Unmarshal([]byte(req.OwnerListCursor), &after) != nil || after.Target == "") {
		return errs.IMErrorCode_MSG_PARAM_ILLEGAL, nil
	}
	// Use the sort index rather than every cached item, since deletion tombstones
	// belong in the synchronization feed and must not reappear in a full list.
	normal := view.QryConvers(math.MaxInt64, math.MaxInt32, false, req.TargetId, req.ChannelType, "", "", visible)
	standard := make(map[ownerListKey]*models.Conversation, len(normal))
	special := make(map[ownerListKey]*pbobjs.Conversation, len(internal))
	keys := make([]ownerListKey, 0, len(normal)+len(internal))
	for _, r := range normal {
		if len(req.Kinds) > 0 {
			kind := "system"
			switch r.ChannelType {
			case pbobjs.ChannelType_Private:
				kind = "normal_dm"
			case pbobjs.ChannelType_Group:
				kind = "normal_group"
			}
			if !slices.Contains(req.Kinds, kind) {
				continue
			}
		}
		if r.IsDeleted != 0 || req.TargetId != "" && req.TargetId != r.TargetId {
			continue
		}
		k := ownerListKey{r.SortTime, r.TargetId, r.ChannelType, r.SubChannel}
		standard[k] = r
		keys = append(keys, k)
	}
	for _, r := range internal {
		if req.TargetId != "" && req.TargetId != r.TargetId || req.ChannelType != pbobjs.ChannelType_Unknown && req.ChannelType != r.ChannelType {
			continue
		}
		k := ownerListKey{r.SortTime, r.TargetId, r.ChannelType, r.SubChannel}
		special[k] = r
		keys = append(keys, k)
	}
	less := func(a, b ownerListKey) bool {
		if a.Time != b.Time {
			if req.Order != 0 {
				return a.Time < b.Time
			}
			return a.Time > b.Time
		}
		if a.Target != b.Target {
			return a.Target < b.Target
		}
		if a.Channel != b.Channel {
			return a.Channel < b.Channel
		}
		return a.Sub < b.Sub
	}
	sort.Slice(keys, func(i, j int) bool { return less(keys[i], keys[j]) })
	start := sort.Search(len(keys), func(i int) bool {
		if req.OwnerListCursor != "" {
			return less(after, keys[i])
		}
		if req.StartTime == 0 {
			return true
		}
		if req.Order != 0 {
			return keys[i].Time > req.StartTime
		}
		return keys[i].Time < req.StartTime
	})
	page := keys[start:]
	count := int(req.Count)
	if count == 0 {
		return errs.IMErrorCode_SUCCESS, &pbobjs.QryConversationsResp{OwnerBusinessList: true, IsFinished: true, Conversations: []*pbobjs.Conversation{}}
	}
	resp := &pbobjs.QryConversationsResp{OwnerBusinessList: true, IsFinished: len(page) <= count}
	if !resp.IsFinished {
		page = page[:count]
		if len(page) > 0 {
			raw, _ := json.Marshal(page[len(page)-1])
			resp.OwnerListCursor = string(raw)
		}
	}
	filtered := make([]*models.Conversation, 0, len(page))
	for _, k := range page {
		if r := standard[k]; r != nil {
			filtered = append(filtered, r)
		}
	}
	code, formatted := fillConvers(ctx, view.UserId, filtered, view)
	if code != 0 {
		return code, nil
	}
	idx := 0
	for _, k := range page {
		if r := special[k]; r != nil {
			resp.Conversations = append(resp.Conversations, r)
		} else {
			resp.Conversations = append(resp.Conversations, formatted[idx])
			idx++
		}
	}
	return errs.IMErrorCode_SUCCESS, resp
}

const ownerUnreadScope = ` FROM mindlink_conversations m
 JOIN mindlink_owner_barriers b ON b.environment=m.environment AND b.tenant_id=m.tenant_id AND b.appkey=m.appkey AND b.owner_id=m.owner_id
 JOIN conversations c ON c.app_key=m.native_appkey AND BINARY c.user_id=BINARY m.owner_im_id AND BINARY c.target_id=BINARY m.native_target_id AND c.channel_type=m.channel_type AND c.sub_channel=''
 WHERE m.appkey=? AND BINARY m.owner_im_id=BINARY ? AND b.read_enabled
 AND m.state IN ('active','disabled') AND c.is_deleted=0 AND (c.latest_unread_msg_index>c.latest_read_msg_index OR c.unread_tag>0)
 AND (m.channel_type=1 OR EXISTS(SELECT 1 FROM groupmembers g WHERE g.app_key=c.app_key AND BINARY g.group_id=BINARY c.target_id AND BINARY g.member_id=BINARY c.user_id))`

func addOwnerUnreadRows(ctx context.Context, view *UserConversations, visible map[string]bool) error {
	var rows []struct {
		TargetId                                 string
		ChannelType                              pbobjs.ChannelType
		LatestUnreadMsgIndex, LatestReadMsgIndex int64
		UndisturbType                            int32
		UnreadTag                                int
	}
	appkey, owner := bases.GetAppKeyFromCtx(ctx), bases.GetRequesterIdFromCtx(ctx)
	err := dbcommons.GetDb().WithContext(ctx).Raw("SELECT c.target_id,c.channel_type,c.latest_unread_msg_index,c.latest_read_msg_index,c.undisturb_type,c.unread_tag"+ownerUnreadScope+" AND m.kind IN ('mindlink_group','owner_avatar_dm')", appkey, owner).Scan(&rows).Error
	if err != nil {
		return err
	}
	var directDMs []struct {
		TargetId                                 string
		ChannelType                              pbobjs.ChannelType
		LatestUnreadMsgIndex, LatestReadMsgIndex int64
		UndisturbType                            int32
		UnreadTag                                int
	}
	err = dbcommons.GetDb().WithContext(ctx).Raw(`SELECT c.target_id,c.channel_type,c.latest_unread_msg_index,c.latest_read_msg_index,c.undisturb_type,c.unread_tag
FROM mindlink_principals p
JOIN mindlink_owner_barriers b ON b.environment=p.environment AND b.tenant_id=p.tenant_id AND b.appkey=p.appkey AND b.owner_id=p.owner_id
JOIN conversations c ON c.app_key=p.native_appkey AND BINARY c.user_id=BINARY ? AND BINARY c.target_id=BINARY p.native_principal_id AND c.channel_type=1 AND c.sub_channel=''
WHERE p.native_appkey=? AND b.read_enabled AND c.is_deleted=0 AND (c.latest_unread_msg_index>c.latest_read_msg_index OR c.unread_tag>0)
AND EXISTS(SELECT 1 FROM mindlink_conversations m WHERE m.environment=p.environment AND m.tenant_id=p.tenant_id AND m.appkey=p.appkey AND m.owner_id=p.owner_id AND BINARY m.owner_im_id=BINARY ?)`,
		owner, appkey, owner).Scan(&directDMs).Error
	if err != nil {
		return err
	}
	rows = append(rows, directDMs...)
	for i := range rows {
		r := &rows[i]
		key := getConverItemKey(r.TargetId, "", r.ChannelType)
		item := view.ConverItemMap[key]
		if item == nil {
			item = &models.Conversation{TargetId: r.TargetId, ChannelType: r.ChannelType}
			view.ConverItemMap[key] = item
		}
		item.IsDeleted = 0
		item.UnreadTag = r.UnreadTag
		item.UndisturbType = r.UndisturbType
		item.LatestUnreadMsgIndex = r.LatestUnreadMsgIndex
		item.LatestReadMsgIndex = r.LatestReadMsgIndex
		visible[key] = true
	}
	return nil
}

func filterNormalConversByKinds(convers []*models.Conversation, kinds []string) []*models.Conversation {
	if len(kinds) == 0 || len(convers) == 0 {
		return convers
	}
	filtered := make([]*models.Conversation, 0, len(convers))
	for _, r := range convers {
		kind := "system"
		switch r.ChannelType {
		case pbobjs.ChannelType_Private:
			kind = "normal_dm"
		case pbobjs.ChannelType_Group:
			kind = "normal_group"
		}
		if slices.Contains(kinds, kind) {
			filtered = append(filtered, r)
		}
	}
	return filtered
}

func ownerPairUnread(ctx context.Context) (bool, error) {
	var exists bool
	err := dbcommons.GetDb().WithContext(ctx).Raw("SELECT EXISTS(SELECT 1"+ownerUnreadScope+" AND m.kind='avatar_pair_group')", bases.GetAppKeyFromCtx(ctx), bases.GetRequesterIdFromCtx(ctx)).Scan(&exists).Error
	return exists, err
}

func hasDirectOwnerAvatarDM(tx *gorm.DB, app, owner, target string, requireVisible bool) (bool, error) {
	var exists bool
	if requireVisible {
		err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM mindlink_principals p
JOIN mindlink_owner_barriers b ON b.environment=p.environment AND b.tenant_id=p.tenant_id AND b.appkey=p.appkey AND b.owner_id=p.owner_id
JOIN conversations c ON c.app_key=p.native_appkey AND BINARY c.user_id=BINARY ? AND BINARY c.target_id=BINARY p.native_principal_id AND c.channel_type=1 AND c.sub_channel='' AND c.is_deleted=0
WHERE p.native_appkey=? AND BINARY p.native_principal_id=BINARY ? AND b.read_enabled
AND EXISTS(SELECT 1 FROM mindlink_conversations m WHERE m.environment=p.environment AND m.tenant_id=p.tenant_id AND m.appkey=p.appkey AND m.owner_id=p.owner_id AND BINARY m.owner_im_id=BINARY ?))`,
			owner, app, target, owner).Scan(&exists).Error
		return exists, err
	}
	err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM mindlink_principals p
JOIN mindlink_owner_barriers b ON b.environment=p.environment AND b.tenant_id=p.tenant_id AND b.appkey=p.appkey AND b.owner_id=p.owner_id
WHERE p.native_appkey=? AND BINARY p.native_principal_id=BINARY ? AND b.read_enabled
AND EXISTS(SELECT 1 FROM mindlink_conversations m WHERE m.environment=p.environment AND m.tenant_id=p.tenant_id AND m.appkey=p.appkey AND m.owner_id=p.owner_id AND BINARY m.owner_im_id=BINARY ?))`,
		app, target, owner).Scan(&exists).Error
	return exists, err
}

// setOwnerMindlinkUndisturb allows the authenticated owner to toggle DND on their
// mindlink_group (and owner_avatar_dm), while keeping avatar_pair_group permanently muted.
func setOwnerMindlinkUndisturb(ctx context.Context, app, owner string, item *pbobjs.UndisturbConverItem) errs.IMErrorCode {
	if item == nil || item.TargetId == "" || item.SubChannel != "" || (item.UndisturbType != 0 && item.UndisturbType != 1) {
		return errs.IMErrorCode_MSG_PARAM_ILLEGAL
	}
	code := errs.IMErrorCode_SUCCESS
	err := dbcommons.GetDb().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var kind string
		res := tx.Raw(`SELECT m.kind FROM mindlink_conversations m
JOIN mindlink_owner_barriers b ON b.environment=m.environment AND b.tenant_id=m.tenant_id AND b.appkey=m.appkey AND b.owner_id=m.owner_id
JOIN conversations c ON c.app_key=m.native_appkey AND BINARY c.user_id=BINARY m.owner_im_id AND BINARY c.target_id=BINARY m.native_target_id AND c.channel_type=m.channel_type AND c.sub_channel=''
WHERE m.appkey=? AND BINARY m.owner_im_id=BINARY ? AND BINARY m.native_target_id=BINARY ? AND m.channel_type=?
AND m.kind IN ('mindlink_group','owner_avatar_dm')
AND m.state IN ('active','disabled') AND m.policy_version>0 AND b.read_enabled AND c.is_deleted=0
AND (m.channel_type=1 OR EXISTS(SELECT 1 FROM groupmembers g WHERE g.app_key=c.app_key AND BINARY g.group_id=BINARY c.target_id AND BINARY g.member_id=BINARY c.user_id)) FOR UPDATE`,
			app, owner, item.TargetId, item.ChannelType).Scan(&kind)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 || kind == "" {
			if item.ChannelType == pbobjs.ChannelType_Private {
				if ok, err := hasDirectOwnerAvatarDM(tx, app, owner, item.TargetId, true); err != nil {
					return err
				} else if ok {
					kind = "owner_avatar_dm"
				}
			}
			if kind == "" {
				code = errs.IMErrorCode_MINDLINK_FORBIDDEN
				return errors.New("mindlink conversation undisturb forbidden")
			}
		}
		return tx.Exec(`UPDATE conversations SET undisturb_type=? WHERE app_key=? AND BINARY user_id=BINARY ? AND BINARY target_id=BINARY ? AND channel_type=? AND sub_channel=''`,
			item.UndisturbType, app, owner, item.TargetId, item.ChannelType).Error
	})
	if err != nil {
		if code == errs.IMErrorCode_SUCCESS {
			return errs.IMErrorCode_API_INTERNAL_RESP_FAIL
		}
		return code
	}
	return errs.IMErrorCode_SUCCESS
}

// clearOwnerMindlinkUnread lets the authenticated owner clear unread on any of their
// three Mindlink conversation types using standard native unread_index semantics.
func clearOwnerMindlinkUnread(ctx context.Context, app, owner string, conver *pbobjs.Conversation) (errs.IMErrorCode, *ClearUnreadConver, bool) {
	if conver == nil || conver.TargetId == "" || conver.SubChannel != "" {
		return errs.IMErrorCode_MSG_PARAM_ILLEGAL, nil, false
	}
	code := errs.IMErrorCode_SUCCESS
	var change *ClearUnreadConver
	var changed bool
	err := dbcommons.GetDb().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row struct {
			BusinessID                               string
			Kind                                     string
			LatestReadMsgIndex, LatestUnreadMsgIndex int64
			UnreadTag                                int32
		}
		res := tx.Raw(`SELECT m.conversation_id AS business_id,m.kind,c.latest_read_msg_index,c.latest_unread_msg_index,c.unread_tag
FROM mindlink_conversations m
JOIN mindlink_owner_barriers b ON b.environment=m.environment AND b.tenant_id=m.tenant_id AND b.appkey=m.appkey AND b.owner_id=m.owner_id
JOIN conversations c ON c.app_key=m.native_appkey AND BINARY c.user_id=BINARY m.owner_im_id AND BINARY c.target_id=BINARY m.native_target_id AND c.channel_type=m.channel_type AND c.sub_channel=''
WHERE m.appkey=? AND BINARY m.owner_im_id=BINARY ? AND BINARY m.native_target_id=BINARY ? AND m.channel_type=?
AND m.kind IN ('mindlink_group','owner_avatar_dm','avatar_pair_group')
AND m.state IN ('active','disabled') AND m.policy_version>0 AND b.read_enabled AND c.is_deleted=0
AND (m.channel_type=1 OR EXISTS(SELECT 1 FROM groupmembers g WHERE g.app_key=c.app_key AND BINARY g.group_id=BINARY c.target_id AND BINARY g.member_id=BINARY c.user_id)) FOR UPDATE`,
			app, owner, conver.TargetId, conver.ChannelType).Scan(&row)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 || row.BusinessID == "" {
			allowed := false
			if conver.ChannelType == pbobjs.ChannelType_Private {
				if ok, err := hasDirectOwnerAvatarDM(tx, app, owner, conver.TargetId, true); err != nil {
					return err
				} else if ok {
					cRes := tx.Raw(`SELECT latest_read_msg_index,latest_unread_msg_index,unread_tag FROM conversations WHERE app_key=? AND BINARY user_id=BINARY ? AND BINARY target_id=BINARY ? AND channel_type=1 AND sub_channel='' AND is_deleted=0 FOR UPDATE`,
						app, owner, conver.TargetId).Scan(&row)
					if cRes.Error != nil {
						return cRes.Error
					}
					if cRes.RowsAffected == 1 {
						row.Kind = "owner_avatar_dm"
						allowed = true
					}
				}
			}
			if !allowed {
				code = errs.IMErrorCode_MINDLINK_FORBIDDEN
				return errors.New("mindlink conversation clear_unread forbidden")
			}
		}
		nextRead := row.LatestUnreadMsgIndex
		if conver.LatestReadIndex > 0 {
			nextRead = min(conver.LatestReadIndex, row.LatestUnreadMsgIndex)
		}
		if nextRead < row.LatestReadMsgIndex {
			nextRead = row.LatestReadMsgIndex
		}
		changed = nextRead > row.LatestReadMsgIndex || row.UnreadTag != 0
		if changed {
			readTime := conver.LatestReadMsgTime
			if readTime <= 0 {
				readTime = time.Now().UnixMilli()
			}
			if err := tx.Exec(`UPDATE conversations SET latest_read_msg_index=GREATEST(latest_read_msg_index,?),latest_read_msg_time=GREATEST(latest_read_msg_time,?),unread_tag=0 WHERE app_key=? AND BINARY user_id=BINARY ? AND BINARY target_id=BINARY ? AND channel_type=? AND sub_channel=''`,
				nextRead, readTime, app, owner, conver.TargetId, conver.ChannelType).Error; err != nil {
				return err
			}
		}
		change = &ClearUnreadConver{
			TargetId:           conver.TargetId,
			ChannelType:        int32(conver.ChannelType),
			LatestReadMsgIndex: nextRead,
			BusinessID:         row.BusinessID,
			Kind:               row.Kind,
		}
		if row.Kind == "avatar_pair_group" {
			change.PairBusinessID = row.BusinessID
		}
		return nil
	})
	if err != nil {
		if code == errs.IMErrorCode_SUCCESS {
			return errs.IMErrorCode_API_INTERNAL_RESP_FAIL, nil, false
		}
		return code, nil, false
	}
	return errs.IMErrorCode_SUCCESS, change, changed
}

// saveOwnerMindlinkConversation updates sort/sync/latest_msg_id on an owner's Mindlink
// conversation without clobbering unread counters or undisturb_type written in SQL.
func saveOwnerMindlinkConversation(ctx context.Context, app, owner string, msg *pbobjs.DownMsg) {
	if msg == nil || owner == "" || msg.TargetId == "" || msg.SubChannel != "" {
		return
	}
	if _, err := bases.AuthorizeOwnerConversation(ctx, app, owner, msg.TargetId, msg.ChannelType, mindlink.OwnerAccessSend); err != nil {
		return
	}
	sortTime := msg.MsgTime
	if msg.IsSend && msgdefines.IsNoAffectSenderConver(msg.Flags) {
		sortTime = 0
	}
	// A delayed native send can arrive after the owner has removed this DM.
	res := dbcommons.GetDb().WithContext(ctx).Exec(`INSERT INTO conversations(app_key,user_id,target_id,channel_type,sub_channel,sort_time,sync_time,latest_msg_id,is_deleted)
VALUES(?,?,?,?,'',?,?,?,0) ON DUPLICATE KEY UPDATE
is_deleted=IF(channel_type=1 AND is_deleted=1 AND VALUES(sync_time)<=sync_time,1,0),
latest_msg_id=IF(is_deleted=0 AND VALUES(sync_time)>=sync_time,VALUES(latest_msg_id),latest_msg_id),
sort_time=IF(is_deleted=0,GREATEST(sort_time,VALUES(sort_time)),sort_time),
sync_time=GREATEST(sync_time,VALUES(sync_time))`,
		app, owner, msg.TargetId, msg.ChannelType, sortTime, msg.MsgTime, msg.MsgId)
	if res.Error == nil && res.RowsAffected > 0 && UserConversContains(app, owner) {
		userConvers := getUserConvers(app, owner)
		userConvers.UpsertCovner(models.Conversation{
			AppKey:      app,
			UserId:      owner,
			TargetId:    msg.TargetId,
			ChannelType: msg.ChannelType,
			SubChannel:  msg.SubChannel,
			LatestMsgId: msg.MsgId,
			SortTime:    sortTime,
			SyncTime:    msg.MsgTime,
		})
	}
}

// delOwnerMindlinkConversation lets the owner hide/remove an owner_avatar_dm from their
// conversation list via standard del_convers, while rejecting mindlink_group and avatar_pair_group.
func delOwnerMindlinkConversation(ctx context.Context, app, owner string, conver *pbobjs.Conversation) errs.IMErrorCode {
	if conver == nil || conver.TargetId == "" || conver.SubChannel != "" {
		return errs.IMErrorCode_MSG_PARAM_ILLEGAL
	}
	code := errs.IMErrorCode_SUCCESS
	err := dbcommons.GetDb().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var exists bool
		res := tx.Raw(`SELECT EXISTS(SELECT 1 FROM mindlink_conversations m
JOIN mindlink_owner_barriers b ON b.environment=m.environment AND b.tenant_id=m.tenant_id AND b.appkey=m.appkey AND b.owner_id=m.owner_id
JOIN conversations c ON c.app_key=m.native_appkey AND BINARY c.user_id=BINARY m.owner_im_id AND BINARY c.target_id=BINARY m.native_target_id AND c.channel_type=1 AND c.sub_channel=''
WHERE m.appkey=? AND BINARY m.owner_im_id=BINARY ? AND BINARY m.native_target_id=BINARY ? AND m.kind='owner_avatar_dm' AND m.channel_type=1
AND m.state IN ('active','disabled') AND m.policy_version>0 AND b.read_enabled)`, app, owner, conver.TargetId).Scan(&exists)
		if res.Error != nil {
			return res.Error
		}
		if !exists && conver.ChannelType == pbobjs.ChannelType_Private {
			if ok, err := hasDirectOwnerAvatarDM(tx, app, owner, conver.TargetId, false); err != nil {
				return err
			} else if ok {
				exists = true
			}
		}
		if !exists || conver.ChannelType != pbobjs.ChannelType_Private {
			code = errs.IMErrorCode_MINDLINK_FORBIDDEN
			return errors.New("mindlink conversation delete forbidden")
		}
		return tx.Exec(`INSERT INTO conversations(app_key,user_id,target_id,channel_type,sub_channel,is_deleted,sync_time)
VALUES(?,?,?,1,'',1,CAST(UNIX_TIMESTAMP(CURRENT_TIMESTAMP(3))*1000 AS SIGNED))
ON DUPLICATE KEY UPDATE is_deleted=1,latest_read_msg_index=GREATEST(latest_read_msg_index,latest_unread_msg_index),unread_tag=0,
sync_time=GREATEST(sync_time+1,VALUES(sync_time))`, app, owner, conver.TargetId).Error
	})
	if err != nil {
		if code == errs.IMErrorCode_SUCCESS {
			return errs.IMErrorCode_API_INTERNAL_RESP_FAIL
		}
		return code
	}
	return errs.IMErrorCode_SUCCESS
}

// setOwnerMindlinkTop lets the owner pin/unpin mindlink_group or owner_avatar_dm via standard top_convers.
func setOwnerMindlinkTop(ctx context.Context, app, owner string, conver *pbobjs.Conversation, topUpdatedTime int64) errs.IMErrorCode {
	if conver == nil || conver.TargetId == "" || conver.SubChannel != "" {
		return errs.IMErrorCode_MSG_PARAM_ILLEGAL
	}
	code := errs.IMErrorCode_SUCCESS
	err := dbcommons.GetDb().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var kind string
		res := tx.Raw(`SELECT m.kind FROM mindlink_conversations m
JOIN mindlink_owner_barriers b ON b.environment=m.environment AND b.tenant_id=m.tenant_id AND b.appkey=m.appkey AND b.owner_id=m.owner_id
JOIN conversations c ON c.app_key=m.native_appkey AND BINARY c.user_id=BINARY m.owner_im_id AND BINARY c.target_id=BINARY m.native_target_id AND c.channel_type=m.channel_type AND c.sub_channel=''
WHERE m.appkey=? AND BINARY m.owner_im_id=BINARY ? AND BINARY m.native_target_id=BINARY ? AND m.channel_type=?
AND m.kind IN ('mindlink_group','owner_avatar_dm')
AND m.state IN ('active','disabled') AND m.policy_version>0 AND b.read_enabled AND c.is_deleted=0
AND (m.channel_type=1 OR EXISTS(SELECT 1 FROM groupmembers g WHERE g.app_key=c.app_key AND BINARY g.group_id=BINARY c.target_id AND BINARY g.member_id=BINARY c.user_id)) FOR UPDATE`,
			app, owner, conver.TargetId, conver.ChannelType).Scan(&kind)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 || kind == "" {
			if conver.ChannelType == pbobjs.ChannelType_Private {
				if ok, err := hasDirectOwnerAvatarDM(tx, app, owner, conver.TargetId, true); err != nil {
					return err
				} else if ok {
					kind = "owner_avatar_dm"
				}
			}
			if kind == "" {
				code = errs.IMErrorCode_MINDLINK_FORBIDDEN
				return errors.New("mindlink conversation top forbidden")
			}
		}
		return tx.Exec(`UPDATE conversations SET is_top=?,top_updated_time=? WHERE app_key=? AND BINARY user_id=BINARY ? AND BINARY target_id=BINARY ? AND channel_type=? AND sub_channel=''`,
			conver.IsTop, topUpdatedTime, app, owner, conver.TargetId, conver.ChannelType).Error
	})
	if err != nil {
		if code == errs.IMErrorCode_SUCCESS {
			return errs.IMErrorCode_API_INTERNAL_RESP_FAIL
		}
		return code
	}
	return errs.IMErrorCode_SUCCESS
}

// markOwnerMindlinkUnread lets the owner set unread_tag on their Mindlink conversations via standard mark_unread.
func markOwnerMindlinkUnread(ctx context.Context, app, owner string, conver *pbobjs.Conversation) (errs.IMErrorCode, bool) {
	if conver == nil || conver.TargetId == "" || conver.SubChannel != "" {
		return errs.IMErrorCode_MSG_PARAM_ILLEGAL, false
	}
	code := errs.IMErrorCode_SUCCESS
	var changed bool
	err := dbcommons.GetDb().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var prev int32
		res := tx.Raw(`SELECT c.unread_tag FROM mindlink_conversations m
JOIN mindlink_owner_barriers b ON b.environment=m.environment AND b.tenant_id=m.tenant_id AND b.appkey=m.appkey AND b.owner_id=m.owner_id
JOIN conversations c ON c.app_key=m.native_appkey AND BINARY c.user_id=BINARY m.owner_im_id AND BINARY c.target_id=BINARY m.native_target_id AND c.channel_type=m.channel_type AND c.sub_channel=''
WHERE m.appkey=? AND BINARY m.owner_im_id=BINARY ? AND BINARY m.native_target_id=BINARY ? AND m.channel_type=?
AND m.kind IN ('mindlink_group','owner_avatar_dm','avatar_pair_group')
AND m.state IN ('active','disabled') AND m.policy_version>0 AND b.read_enabled AND c.is_deleted=0
AND (m.channel_type=1 OR EXISTS(SELECT 1 FROM groupmembers g WHERE g.app_key=c.app_key AND BINARY g.group_id=BINARY c.target_id AND BINARY g.member_id=BINARY c.user_id)) FOR UPDATE`,
			app, owner, conver.TargetId, conver.ChannelType).Scan(&prev)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			allowed := false
			if conver.ChannelType == pbobjs.ChannelType_Private {
				if ok, err := hasDirectOwnerAvatarDM(tx, app, owner, conver.TargetId, true); err != nil {
					return err
				} else if ok {
					cRes := tx.Raw(`SELECT unread_tag FROM conversations WHERE app_key=? AND BINARY user_id=BINARY ? AND BINARY target_id=BINARY ? AND channel_type=1 AND sub_channel='' AND is_deleted=0 FOR UPDATE`,
						app, owner, conver.TargetId).Scan(&prev)
					if cRes.Error != nil {
						return cRes.Error
					}
					allowed = cRes.RowsAffected == 1
				}
			}
			if !allowed {
				code = errs.IMErrorCode_MINDLINK_FORBIDDEN
				return errors.New("mindlink conversation mark_unread forbidden")
			}
		}
		changed = prev != conver.UnreadTag
		if changed {
			return tx.Exec(`UPDATE conversations SET unread_tag=? WHERE app_key=? AND BINARY user_id=BINARY ? AND BINARY target_id=BINARY ? AND channel_type=? AND sub_channel=''`,
				conver.UnreadTag, app, owner, conver.TargetId, conver.ChannelType).Error
		}
		return nil
	})
	if err != nil {
		if code == errs.IMErrorCode_SUCCESS {
			return errs.IMErrorCode_API_INTERNAL_RESP_FAIL, false
		}
		return code, false
	}
	return errs.IMErrorCode_SUCCESS, changed
}

func NotifyOwnerDMVisibility(ctx context.Context, owner, target string, hidden bool) {
	item := &Conversation{TargetId: target, ChannelType: 1}
	var cmd any = DelConvers{Conversations: []*Conversation{item}}
	typ := msgdefines.CmdMsgType_DelConvers
	if !hidden {
		stamp := time.Now().UnixMilli()
		item.SyncTime = &stamp
		cmd = AddNilConver{Conversation: item}
		typ = msgdefines.CmdMsgType_AddConver
	}
	data, _ := json.Marshal(cmd)
	commonservices.AsyncPrivateMsg(ctx, owner, owner, &pbobjs.UpMsg{MsgType: typ, MsgContent: data, Flags: msgdefines.SetCmdMsg(0)})
}
