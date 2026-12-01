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

type OwnerPairReadActor struct{ bases.BaseActor }

func (*OwnerPairReadActor) CreateInputObj() proto.Message { return &pbobjs.OwnerPairReadReq{} }
func (actor *OwnerPairReadActor) OnReceive(ctx context.Context, input proto.Message) {
	owner := bases.GetRequesterIdFromCtx(ctx)
	code := errs.IMErrorCode_MINDLINK_FORBIDDEN
	var receipt *pbobjs.OwnerPairReadResp
	if req, ok := input.(*pbobjs.OwnerPairReadReq); ok && owner != "" && bases.GetTargetIdFromCtx(ctx) == owner {
		var changed bool
		code, receipt, changed = services.SetOwnerPairRead(ctx, req)
		if changed {
			data, _ := json.Marshal(services.ClearUnreadConvers{Conversations: []*services.ClearUnreadConver{{TargetId: receipt.GroupId, ChannelType: int32(pbobjs.ChannelType_Group), LatestReadMsgIndex: receipt.ReadIndex, PairBusinessID: receipt.ConversationId}}})
			commonservices.AsyncPrivateMsg(ctx, owner, owner, &pbobjs.UpMsg{MsgType: msgdefines.CmdMsgType_ClearUnread, MsgContent: data, Flags: msgdefines.SetCmdMsg(0)})
		}
	}
	actor.Sender.Tell(bases.CreateQueryAckWraper(ctx, code, receipt), actorsystem.NoSender)
}
