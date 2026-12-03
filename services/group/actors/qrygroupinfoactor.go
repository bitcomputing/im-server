package actors

import (
	"context"
	"im-server/commons/bases"
	"im-server/commons/errs"
	"im-server/commons/gmicro/actorsystem"
	"im-server/commons/mindlink"
	"im-server/commons/pbdefines/pbobjs"
	"im-server/services/commonservices/logs"
	"im-server/services/group/services"

	"google.golang.org/protobuf/proto"
)

type QryGroupInfoActor struct {
	bases.BaseActor
}

func (actor *QryGroupInfoActor) OnReceive(ctx context.Context, input proto.Message) {
	if req, ok := input.(*pbobjs.GroupInfoReq); ok {
		logs.WithContext(ctx).Infof("group_id:%s", req.GroupId)
		if _, _, authErr := bases.CheckOrAuthorizeOwner(ctx, bases.GetAppKeyFromCtx(ctx), bases.GetRequesterIdFromCtx(ctx), req.GroupId, pbobjs.ChannelType_Group, mindlink.OwnerAccessRead); authErr != nil {
			ack := bases.CreateQueryAckWraper(ctx, bases.NativePolicyCode(authErr), nil)
			actor.Sender.Tell(ack, actorsystem.NoSender)
			return
		}
		code, info := services.QryGroupInfo(ctx, req)
		ack := bases.CreateQueryAckWraper(ctx, code, info)
		actor.Sender.Tell(ack, actorsystem.NoSender)
		logs.WithContext(ctx).Infof("code:%d", code)
	} else {
		ack := bases.CreateQueryAckWraper(ctx, errs.IMErrorCode_PBILLEGAL, nil)
		actor.Sender.Tell(ack, actorsystem.NoSender)
		logs.WithContext(ctx).Errorf("input is illigal")
	}
}

func (actor *QryGroupInfoActor) CreateInputObj() proto.Message {
	return &pbobjs.GroupInfoReq{}
}
