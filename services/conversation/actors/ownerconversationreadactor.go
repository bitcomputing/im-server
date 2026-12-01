package actors

import (
	"context"
	"encoding/json"

	"google.golang.org/protobuf/proto"
	"im-server/commons/bases"
	"im-server/commons/errs"
	"im-server/commons/gmicro/actorsystem"
	"im-server/commons/pbdefines/pbobjs"
	"im-server/services/commonservices"
	"im-server/services/commonservices/msgdefines"
	"im-server/services/conversation/services"
)

type OwnerConversationReadActor struct{ bases.BaseActor }

func (*OwnerConversationReadActor) CreateInputObj() proto.Message {
	return &pbobjs.OwnerConversationReadReq{}
}
func (actor *OwnerConversationReadActor) OnReceive(ctx context.Context, input proto.Message) {
	owner := bases.GetRequesterIdFromCtx(ctx)
	code := errs.IMErrorCode_MINDLINK_FORBIDDEN
	var receipt *pbobjs.OwnerConversationReadResp
	if req, ok := input.(*pbobjs.OwnerConversationReadReq); ok && owner != "" && bases.GetTargetIdFromCtx(ctx) == owner {
		var changed bool
		code, receipt, changed = services.SetOwnerConversationRead(ctx, req)
		if changed {
			change := &services.ClearUnreadConver{TargetId: receipt.TargetId, ChannelType: int32(receipt.ChannelType), LatestReadMsgIndex: receipt.ReadIndex, BusinessID: receipt.ConversationId, Kind: receipt.Kind}
			if receipt.Kind == "avatar_pair_group" {
				change.PairBusinessID = receipt.ConversationId
			}
			data, _ := json.Marshal(services.ClearUnreadConvers{Conversations: []*services.ClearUnreadConver{change}})
			commonservices.AsyncPrivateMsg(ctx, owner, owner, &pbobjs.UpMsg{MsgType: msgdefines.CmdMsgType_ClearUnread, MsgContent: data, Flags: msgdefines.SetCmdMsg(0)})
		}
	}
	actor.Sender.Tell(bases.CreateQueryAckWraper(ctx, code, receipt), actorsystem.NoSender)
}
