package bases

import (
	"context"
	"testing"

	"im-server/commons/pbdefines/pbobjs"
)

func TestIsAuthorizedOwnerNativeRoute(t *testing.T) {
	baseCtx := context.Background()
	makeCtx := func(method string, rpcType pbobjs.RpcMsgType, requester, target string) context.Context {
		ctx := context.WithValue(baseCtx, CtxKey_Method, method)
		ctx = context.WithValue(ctx, CtxKey_RpcType, rpcType)
		ctx = context.WithValue(ctx, CtxKey_RequesterId, requester)
		ctx = context.WithValue(ctx, CtxKey_TargetId, target)
		return ctx
	}

	// Conversation operations: owner self-scoped allowed, cross-user rejected.
	if !isAuthorizedOwnerNativeRoute(makeCtx("qry_conver", pbobjs.RpcMsgType_QueryMsg, "owner-1", "owner-1"), &pbobjs.QryConverReq{TargetId: "ma123", ChannelType: pbobjs.ChannelType_Private}, "conversation") {
		t.Fatal("expected owner qry_conver to pass gateway check")
	}
	if isAuthorizedOwnerNativeRoute(makeCtx("qry_conver", pbobjs.RpcMsgType_QueryMsg, "owner-1", "owner-2"), &pbobjs.QryConverReq{TargetId: "ma123", ChannelType: pbobjs.ChannelType_Private}, "conversation") {
		t.Fatal("cross-user qry_conver must not bypass gateway check")
	}
	for _, method := range []string{"del_convers", "top_convers", "mark_unread"} {
		if !isAuthorizedOwnerNativeRoute(makeCtx(method, pbobjs.RpcMsgType_QueryMsg, "owner-1", "owner-1"), &pbobjs.ConversationsReq{}, "conversation") {
			t.Fatalf("expected owner %s to pass gateway check", method)
		}
		if isAuthorizedOwnerNativeRoute(makeCtx(method, pbobjs.RpcMsgType_QueryMsg, "owner-1", "owner-2"), &pbobjs.ConversationsReq{}, "conversation") {
			t.Fatalf("cross-user %s must not bypass gateway check", method)
		}
	}
	if !isAuthorizedOwnerNativeRoute(makeCtx("undisturb_convers", pbobjs.RpcMsgType_QueryMsg, "owner-1", "owner-1"), &pbobjs.UndisturbConversReq{}, "conversation") {
		t.Fatal("expected owner undisturb_convers to pass gateway check")
	}
	if !isAuthorizedOwnerNativeRoute(makeCtx("clear_unread", pbobjs.RpcMsgType_QueryMsg, "owner-1", "owner-1"), &pbobjs.ClearUnreadReq{}, "conversation") {
		t.Fatal("expected owner clear_unread to pass gateway check")
	}

	// Send message: p_msg and g_msg pass gateway check for requester; s_msg and g_add_members remain blocked.
	if !isAuthorizedOwnerNativeRoute(makeCtx("p_msg", pbobjs.RpcMsgType_UserPub, "owner-1", "ma123"), &pbobjs.UpMsg{}, "message") {
		t.Fatal("expected p_msg to pass gateway check for handler authorization")
	}
	if !isAuthorizedOwnerNativeRoute(makeCtx("g_msg", pbobjs.RpcMsgType_UserPub, "owner-1", "mg123"), &pbobjs.UpMsg{}, "group") {
		t.Fatal("expected g_msg to pass gateway check for handler authorization")
	}
	if isAuthorizedOwnerNativeRoute(makeCtx("s_msg", pbobjs.RpcMsgType_UserPub, "owner-1", "ma123"), &pbobjs.UpMsg{}, "message") {
		t.Fatal("s_msg must remain blocked by native fence")
	}
	if isAuthorizedOwnerNativeRoute(makeCtx("g_add_members", pbobjs.RpcMsgType_QueryMsg, "owner-1", "mg123"), &pbobjs.GroupMembersReq{}, "group") {
		t.Fatal("g_add_members must remain blocked by native fence")
	}

	// History read: qry_hismsgs / qry_hismsg_by_ids / qry_first_unread_msg pass gateway check; sub-channel rejected.
	if !isAuthorizedOwnerNativeRoute(makeCtx("qry_hismsgs", pbobjs.RpcMsgType_QueryMsg, "owner-1", "mg123"), &pbobjs.QryHisMsgsReq{TargetId: "mg123", ChannelType: pbobjs.ChannelType_Group}, "historymsg") {
		t.Fatal("expected qry_hismsgs to pass gateway check for handler authorization")
	}
	if isAuthorizedOwnerNativeRoute(makeCtx("qry_hismsgs", pbobjs.RpcMsgType_QueryMsg, "owner-1", "mg123"), &pbobjs.QryHisMsgsReq{TargetId: "mg123", SubChannel: "sub", ChannelType: pbobjs.ChannelType_Group}, "historymsg") {
		t.Fatal("sub-channel qry_hismsgs must remain blocked")
	}
	if !isAuthorizedOwnerNativeRoute(makeCtx("qry_hismsg_by_ids", pbobjs.RpcMsgType_QueryMsg, "owner-1", "mg123"), &pbobjs.QryHisMsgByIdsReq{TargetId: "mg123", ChannelType: pbobjs.ChannelType_Group}, "historymsg") {
		t.Fatal("expected qry_hismsg_by_ids to pass gateway check")
	}
	if !isAuthorizedOwnerNativeRoute(makeCtx("qry_first_unread_msg", pbobjs.RpcMsgType_QueryMsg, "owner-1", "mg123"), &pbobjs.QryFirstUnreadMsgReq{TargetId: "mg123", ChannelType: pbobjs.ChannelType_Group}, "historymsg") {
		t.Fatal("expected qry_first_unread_msg to pass gateway check")
	}
	if isAuthorizedOwnerNativeRoute(makeCtx("add_hismsg", pbobjs.RpcMsgType_QueryMsg, "owner-1", "mg123"), &pbobjs.AddHisMsgReq{SenderId: "owner-1"}, "historymsg") {
		t.Fatal("client QueryMsg add_hismsg must be blocked")
	}
	if !isAuthorizedOwnerNativeRoute(makeCtx("add_hismsg", pbobjs.RpcMsgType_ServerPub, "owner-1", "mg123"), &pbobjs.AddHisMsgReq{SenderId: "owner-1"}, "historymsg") {
		t.Fatal("internal ServerPub add_hismsg should pass gateway check")
	}
	if !isAuthorizedOwnerNativeRoute(makeCtx("msg_sub", pbobjs.RpcMsgType_ServerPub, "owner-1", "mg123"), &pbobjs.SubMsgs{}, "subscriptions") {
		t.Fatal("internal ServerPub msg_sub should pass gateway check")
	}
	if isAuthorizedOwnerNativeRoute(makeCtx("sendbox", pbobjs.RpcMsgType_UserPub, "owner-1", "owner-1"), &pbobjs.DownMsg{}, "message") {
		t.Fatal("client UserPub sendbox must be blocked")
	}
	if !isAuthorizedOwnerNativeRoute(makeCtx("sendbox", pbobjs.RpcMsgType_ServerPub, "owner-1", "owner-1"), &pbobjs.DownMsg{}, "message") {
		t.Fatal("internal ServerPub sendbox should pass gateway check")
	}
	if isAuthorizedOwnerNativeRoute(makeCtx("add_conver", pbobjs.RpcMsgType_QueryMsg, "owner-1", "owner-1"), &pbobjs.Conversation{Msg: &pbobjs.DownMsg{}}, "conversation") {
		t.Fatal("client QueryMsg add_conver must be blocked")
	}
	if !isAuthorizedOwnerNativeRoute(makeCtx("add_conver", pbobjs.RpcMsgType_ServerPub, "owner-1", "owner-1"), &pbobjs.Conversation{Msg: &pbobjs.DownMsg{}}, "conversation") {
		t.Fatal("internal ServerPub add_conver should pass gateway check")
	}
	if !isAuthorizedOwnerNativeRoute(makeCtx("qry_user_info", pbobjs.RpcMsgType_QueryMsg, "owner-1", "ma123"), &pbobjs.UserIdReq{UserId: "ma123"}, "usermanager") {
		t.Fatal("qry_user_info should pass gateway check for actor owner authorization")
	}
	if !isAuthorizedOwnerNativeRoute(makeCtx("qry_group_info", pbobjs.RpcMsgType_QueryMsg, "owner-1", "mg123"), &pbobjs.GroupInfoReq{GroupId: "mg123"}, "group") {
		t.Fatal("qry_group_info should pass gateway check for actor owner authorization")
	}
}
