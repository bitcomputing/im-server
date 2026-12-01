package services

import (
	"context"
	"encoding/hex"
	"errors"
	"strconv"

	"gorm.io/gorm"
	"im-server/commons/bases"
	"im-server/commons/dbcommons"
	"im-server/commons/errs"
	"im-server/commons/pbdefines/pbobjs"
	"im-server/services/conversation/storages/dbs"
)

// SetOwnerConversationRead resolves the native channel from the authenticated owner's projection.
// Holding the grant and inbox row through commit serializes revocation, delivery and reads.
func SetOwnerConversationRead(ctx context.Context, req *pbobjs.OwnerConversationReadReq) (errs.IMErrorCode, *pbobjs.OwnerConversationReadResp, bool) {
	app, owner := bases.GetAppKeyFromCtx(ctx), bases.GetRequesterIdFromCtx(ctx)
	if req == nil || app == "" || owner == "" || len(req.ConversationId) != 64 {
		return errs.IMErrorCode_MSG_PARAM_ILLEGAL, nil, false
	}
	position, err := strconv.ParseInt(req.SeenSeq, 10, 64)
	if err != nil || position <= 0 || strconv.FormatInt(position, 10) != req.SeenSeq {
		return errs.IMErrorCode_MSG_PARAM_ILLEGAL, nil, false
	}
	if id, err := hex.DecodeString(req.ConversationId); err != nil || hex.EncodeToString(id) != req.ConversationId {
		return errs.IMErrorCode_MSG_PARAM_ILLEGAL, nil, false
	}
	code := errs.IMErrorCode_SUCCESS
	var receipt *pbobjs.OwnerConversationReadResp
	var changed bool
	err = dbcommons.GetDb().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row struct {
			TargetId, Kind                           string
			ChannelType                              pbobjs.ChannelType
			LatestReadMsgIndex, LatestUnreadMsgIndex int64
		}
		result := tx.Raw(`SELECT m.kind,c.channel_type,c.target_id,c.latest_read_msg_index,c.latest_unread_msg_index
FROM mindlink_conversations m
JOIN mindlink_owner_barriers b ON b.environment=m.environment AND b.tenant_id=m.tenant_id AND b.appkey=m.appkey AND b.owner_id=m.owner_id
JOIN conversations c ON c.app_key=m.native_appkey AND BINARY c.user_id=BINARY m.owner_im_id AND BINARY c.target_id=BINARY m.native_target_id AND c.channel_type=m.channel_type AND c.sub_channel=''
WHERE m.appkey=? AND BINARY m.owner_im_id=BINARY ? AND m.conversation_id=?
AND ((m.kind='owner_avatar_dm' AND m.channel_type=1) OR (m.kind IN ('mindlink_group','avatar_pair_group') AND m.channel_type=2 AND EXISTS (SELECT 1 FROM groupmembers g WHERE g.app_key=c.app_key AND BINARY g.group_id=BINARY c.target_id AND BINARY g.member_id=BINARY c.user_id)))
AND m.policy_version>0 AND m.state IN ('active','disabled')
AND b.read_enabled AND b.list_projection_ready AND c.is_deleted=0 FOR UPDATE`, app, owner, req.ConversationId).Scan(&row)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 || (bases.GetMethodFromCtx(ctx) == "owner_pair_read" && row.Kind != "avatar_pair_group") {
			code = errs.IMErrorCode_MINDLINK_FORBIDDEN
			return errors.New("conversation is not readable by this owner")
		}
		var state *pbobjs.ConverSeenState
		code, state = SetConverSeenWithTx(ctx, tx, &pbobjs.SetConverSeenReq{TargetId: row.TargetId, ChannelType: row.ChannelType, SeenSeq: position})
		if code != errs.IMErrorCode_SUCCESS {
			return errors.New("conversation read rejected")
		}
		index, err := (dbs.SeenDao{DB: tx}).AdvanceOwnerReadIndex(app, owner, row.TargetId, row.ChannelType, state.SeenSeq)
		if err != nil {
			return err
		}
		index = max(row.LatestReadMsgIndex, min(index, row.LatestUnreadMsgIndex))
		changed = index > row.LatestReadMsgIndex
		receipt = &pbobjs.OwnerConversationReadResp{ConversationId: req.ConversationId, TargetId: row.TargetId, SeenSeq: strconv.FormatInt(state.SeenSeq, 10), LatestSeq: strconv.FormatInt(state.LatestSeq, 10), ReadIndex: index, Kind: row.Kind, ChannelType: row.ChannelType}
		return nil
	})
	if err != nil {
		if code == errs.IMErrorCode_SUCCESS {
			code = errs.IMErrorCode_API_INTERNAL_RESP_FAIL
		}
		return code, nil, false
	}
	return code, receipt, changed
}
