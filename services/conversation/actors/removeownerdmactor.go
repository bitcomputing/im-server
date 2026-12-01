package actors

import (
	"context"

	"google.golang.org/protobuf/proto"

	"im-server/commons/bases"
	"im-server/commons/errs"
	"im-server/commons/gmicro/actorsystem"
	"im-server/commons/pbdefines/pbobjs"
	"im-server/services/conversation/services"
)

type RemoveOwnerDMActor struct{ bases.BaseActor }

func (*RemoveOwnerDMActor) CreateInputObj() proto.Message { return &pbobjs.ConversationBusiness{} }
func (actor *RemoveOwnerDMActor) OnReceive(ctx context.Context, input proto.Message) {
	owner := bases.GetRequesterIdFromCtx(ctx)
	code := errs.IMErrorCode_MINDLINK_FORBIDDEN
	var row *pbobjs.Conversation
	if req, ok := input.(*pbobjs.ConversationBusiness); ok && owner != "" && owner == bases.GetTargetIdFromCtx(ctx) {
		var changed bool
		code, row, changed = services.RemoveOwnerDM(ctx, req.BusinessId)
		if changed {
			services.NotifyOwnerDMVisibility(ctx, owner, row.TargetId, true)
		}
	}
	actor.Sender.Tell(bases.CreateQueryAckWraper(ctx, code, row), actorsystem.NoSender)
}
