package mindlink

import (
	"context"
	"database/sql"
	"google.golang.org/protobuf/proto"
	"im-server/commons/pbdefines/pbobjs"
)

// OwnerInboxReadable is a read-only exception for an exact durable inbox entry.
// Selectors or a matching owner alone never authorize a supplied message body.
func (f *NativeFence) OwnerInboxReadable(ctx context.Context, appkey, owner string, msg *pbobjs.DownMsg) (bool, error) {
	if f == nil || f.db == nil || !f.verified {
		return false, ErrNotReady
	}
	if ctx == nil || appkey == "" || owner == "" || msg == nil || msg.MsgId == "" {
		return false, ErrInvalidRequest
	}
	box := "inboxmsgs"
	if msg.IsSend {
		box = "sendboxmsgs"
	}
	rows, err := f.db.QueryContext(ctx, `SELECT i.msg_body FROM `+box+` i
 JOIN mindlink_conversations c ON c.native_appkey=i.app_key AND BINARY c.owner_im_id=BINARY i.user_id AND BINARY c.native_target_id=BINARY i.target_id AND c.channel_type=i.channel_type
 JOIN mindlink_owner_barriers b ON b.environment=c.environment AND b.tenant_id=c.tenant_id AND b.appkey=c.appkey AND b.owner_id=c.owner_id
 WHERE i.app_key=? AND BINARY i.user_id=? AND BINARY i.msg_id=? AND BINARY i.target_id=? AND i.channel_type=? AND c.state IN ('active','disabled') AND b.read_enabled=TRUE AND ?=''`, appkey, owner, msg.MsgId, msg.TargetId, int32(msg.ChannelType), msg.SubChannel)
	if err != nil {
		return false, ErrUnknownResult
	}
	defer rows.Close()
	matchMsg := func(r *sql.Rows) (bool, error) {
		found := false
		for r.Next() {
			var raw []byte
			var stored pbobjs.DownMsg
			if r.Scan(&raw) != nil || proto.Unmarshal(raw, &stored) != nil {
				return false, ErrUnknownResult
			}
			if found {
				return false, ErrUnknownResult
			}
			if !proto.Equal(&stored, msg) {
				return false, nil
			}
			found = true
		}
		if r.Err() != nil {
			return false, ErrUnknownResult
		}
		return found, nil
	}
	found, err := matchMsg(rows)
	if err != nil || found {
		return found, err
	}
	if msg.ChannelType == pbobjs.ChannelType_Private && msg.SubChannel == "" {
		dmRows, dmErr := f.db.QueryContext(ctx, `SELECT i.msg_body FROM `+box+` i
 JOIN mindlink_principals p ON p.native_appkey=i.app_key AND BINARY p.native_principal_id=BINARY i.target_id
 JOIN mindlink_owner_barriers b ON b.environment=p.environment AND b.tenant_id=p.tenant_id AND b.appkey=p.appkey AND b.owner_id=p.owner_id
 WHERE i.app_key=? AND BINARY i.user_id=? AND BINARY i.msg_id=? AND BINARY i.target_id=? AND i.channel_type=1 AND b.read_enabled=TRUE
 AND EXISTS(SELECT 1 FROM mindlink_conversations m WHERE m.environment=p.environment AND m.tenant_id=p.tenant_id AND m.appkey=p.appkey AND m.owner_id=p.owner_id AND BINARY m.owner_im_id=BINARY i.user_id)`,
			appkey, owner, msg.MsgId, msg.TargetId)
		if dmErr != nil {
			return false, ErrUnknownResult
		}
		defer dmRows.Close()
		return matchMsg(dmRows)
	}
	return false, nil
}
