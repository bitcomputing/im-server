package services

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"

	"im-server/commons/bases"
	"im-server/commons/dbcommons"
	"im-server/commons/errs"
	"im-server/commons/pbdefines/pbobjs"
	"im-server/services/commonservices"
	"im-server/services/commonservices/msgdefines"
)

// The owner's inbox is persisted by Mindlink delivery and may have no cached conversation.
func RemoveOwnerDM(ctx context.Context, id string) (errs.IMErrorCode, *pbobjs.Conversation, bool) {
	app, owner := bases.GetAppKeyFromCtx(ctx), bases.GetRequesterIdFromCtx(ctx)
	raw, err := hex.DecodeString(id)
	if len(raw) != 32 || err != nil || hex.EncodeToString(raw) != id || owner == "" || app == "" {
		return errs.IMErrorCode_MSG_PARAM_ILLEGAL, nil, false
	}
	var row struct {
		TargetId  string
		IsDeleted bool
	}
	err = dbcommons.GetDb().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Raw(`SELECT c.target_id,c.is_deleted FROM mindlink_conversations m
JOIN mindlink_owner_barriers b ON b.environment=m.environment AND b.tenant_id=m.tenant_id AND b.appkey=m.appkey AND b.owner_id=m.owner_id
JOIN conversations c ON c.app_key=m.native_appkey AND BINARY c.user_id=BINARY m.owner_im_id AND BINARY c.target_id=BINARY m.native_target_id AND c.channel_type=1 AND c.sub_channel=''
WHERE m.appkey=? AND BINARY m.owner_im_id=BINARY ? AND m.conversation_id=? AND m.kind='owner_avatar_dm' AND m.channel_type=1 AND m.state IN ('active','disabled') AND m.policy_version>0 AND b.read_enabled FOR UPDATE`, app, owner, id).Scan(&row)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if row.IsDeleted {
			return nil
		}
		return tx.Exec(`UPDATE conversations SET is_deleted=1,sync_time=GREATEST(sync_time+1,CAST(UNIX_TIMESTAMP(CURRENT_TIMESTAMP(3))*1000 AS SIGNED)) WHERE app_key=? AND BINARY user_id=BINARY ? AND BINARY target_id=BINARY ? AND channel_type=1 AND sub_channel=''`, app, owner, row.TargetId).Error
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errs.IMErrorCode_MINDLINK_FORBIDDEN, nil, false
	}
	if err != nil {
		return errs.IMErrorCode_API_INTERNAL_RESP_FAIL, nil, false
	}
	return errs.IMErrorCode_SUCCESS, &pbobjs.Conversation{TargetId: row.TargetId, ChannelType: pbobjs.ChannelType_Private, Business: &pbobjs.ConversationBusiness{Type: "owner_avatar_dm", BusinessId: id}, IsDelete: 1}, !row.IsDeleted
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
