package actors

import (
	"context"
	"im-server/commons/bases"
	"im-server/commons/pbdefines/pbobjs"
	"im-server/services/commonservices/logs"
	"im-server/services/pushmanager/services"

	"google.golang.org/protobuf/proto"
)

type MindlinkPushActor struct {
	bases.BaseActor
}

func (actor *MindlinkPushActor) OnReceive(ctx context.Context, input proto.Message) {
	if req, ok := input.(*pbobjs.PushData); ok {
		logs.WithContext(ctx).Infof("mindlink_push user_id:%s\tmsg_id:%s", bases.GetTargetIdFromCtx(ctx), req.MsgId)
		services.SendMindlinkPush(ctx, bases.GetTargetIdFromCtx(ctx), req)
	} else {
		logs.WithContext(ctx).Infof("mindlink_push input is illegal")
	}
}

func (actor *MindlinkPushActor) CreateInputObj() proto.Message {
	return &pbobjs.PushData{}
}
