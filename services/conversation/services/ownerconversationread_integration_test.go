//go:build integration

package services

import (
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"im-server/commons/bases"
	"im-server/commons/pbdefines/pbobjs"
	"im-server/services/commonservices"
)

func TestOwnerConversationReadAdvancesOnlyDisplayedMessages(t *testing.T) {
	for _, kind := range []string{"owner_avatar_dm", "mindlink_group", "avatar_pair_group"} {
		t.Run(kind, func(t *testing.T) { testOwnerRead(t, kind) })
	}
}

func testOwnerRead(t *testing.T, kind string) {
	db, ctx, _ := nativeReadFixture(t)
	channel := pbobjs.ChannelType_Group
	history := "g_hismsgs"
	if kind == "owner_avatar_dm" {
		channel = pbobjs.ChannelType_Private
		history = "p_hismsgs"
	}
	target := "read-target"
	conver := commonservices.GetConversationId("42", target, channel)
	id := strings.Repeat("e", 64)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE mindlink_owner_barriers SET list_projection_ready=FALSE, write_enabled=FALSE")
	members := `[{"avatar_id":"A"}]`
	if kind == "avatar_pair_group" {
		members = `[{"avatar_id":"A"},{"avatar_id":"B"}]`
	}
	exec("INSERT INTO mindlink_conversations(environment,tenant_id,appkey,owner_id,conversation_id,kind,channel_type,native_target_id,owner_im_id,policy_version,state,members_json) VALUES('dev','list-tenant','list-app','42',?,?,?,?,'42',1,'active',?)", id, kind, channel, target, members)
	if channel == pbobjs.ChannelType_Group {
		exec("INSERT INTO groupmembers(app_key,group_id,member_id) VALUES('list-app',?,'42')", target)
	}
	exec("INSERT INTO conversations(app_key,user_id,target_id,channel_type,latest_unread_msg_index) VALUES('list-app','42',?,?,2)", target, channel)
	for i := int64(1); i <= 2; i++ {
		mid := strconv.FormatInt(i, 10)
		body, err := proto.Marshal(&pbobjs.DownMsg{MsgId: mid, TargetId: target, ChannelType: channel, MsgSeqNo: i + 20, UnreadIndex: i})
		if err != nil {
			t.Fatal(err)
		}
		exec("INSERT INTO "+history+"(app_key,conver_id,msg_id,msg_seq_no,send_time,msg_body) VALUES('list-app',?,?,?,?,?)", conver, mid, i+20, i, body)
		exec("INSERT INTO inboxmsgs(app_key,user_id,target_id,channel_type,msg_id,msg_body) VALUES('list-app','42',?,?,?,?)", target, channel, mid, body)
		exec("UPDATE conversations SET latest_msg=? WHERE target_id=?", body, target)
	}
	req := &pbobjs.OwnerConversationReadReq{ConversationId: id, SeenSeq: "21"}
	if code, _, _ := SetOwnerConversationRead(bases.CreateRpcCtx("list-app", "ordinary-peer"), req); code == 0 {
		t.Fatal("foreign owner")
	}
	for i, step := range []struct {
		pos          string
		index        int64
		changed, dot bool
	}{
		{"21", 1, true, true}, {"21", 1, false, true}, {"22", 2, true, false}, {"21", 2, false, false},
	} {
		req.SeenSeq = step.pos
		code, receipt, changed := SetOwnerConversationRead(ctx, req)
		if code != 0 || changed != step.changed || receipt.ReadIndex != step.index || receipt.SeenSeq != strconv.FormatInt(20+step.index, 10) || receipt.ConversationId != id || receipt.TargetId != target || receipt.Kind != kind || receipt.ChannelType != channel {
			t.Fatalf("read %s: code=%d receipt=%v changed=%t", step.pos, code, receipt, changed)
		}
		if i == 0 {
			// The first displayed position is committed before this account switches lists.
			rows, ready, err := ownerListRows(ctx, target, kind)
			if err != nil || ready || len(rows) != 0 {
				t.Fatalf("marking read enabled the owner list: ready=%t rows=%v err=%v", ready, rows, err)
			}
			exec("UPDATE mindlink_owner_barriers SET list_projection_ready=TRUE")
		}
		rows, ready, err := ownerListRows(ctx, target, kind)
		if err != nil || !ready || len(rows) != 1 || rows[0].UnreadCount != 2-step.index || rows[0].LatestReadIndex != step.index {
			t.Fatalf("owner list after read %s: rows=%v ready=%t err=%v", step.pos, rows, ready, err)
		}
		if dot, e := ownerPairUnread(ctx); e != nil || dot != (step.dot && kind == "avatar_pair_group") {
			t.Fatalf("folder dot=%t err=%v", dot, e)
		}
	}
	req.SeenSeq = "23"
	if code, _, _ := SetOwnerConversationRead(ctx, req); code == 0 {
		t.Fatal("acknowledged a future position")
	}
	req.SeenSeq = "21"
	if channel == pbobjs.ChannelType_Group {
		exec("DELETE FROM groupmembers WHERE group_id=? AND member_id='42'", target)
		if code, _, _ := SetOwnerConversationRead(ctx, req); code == 0 {
			t.Fatal("accepted former member")
		}
		exec("INSERT INTO groupmembers(app_key,group_id,member_id) VALUES('list-app',?,'42')", target)
	}
	exec("UPDATE mindlink_owner_barriers SET list_projection_ready=FALSE, read_enabled=FALSE")
	if code, _, _ := SetOwnerConversationRead(ctx, req); code == 0 {
		t.Fatal("accepted a revoked read grant")
	}
}

func TestRemoveOwnerDMCommitsOnlyOwnedPrivateRow(t *testing.T) {
	db, ctx, _ := nativeReadFixture(t)
	const target = "uncached-avatar"
	id := strings.Repeat("d", 64)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE mindlink_owner_barriers SET write_enabled=FALSE,list_projection_ready=FALSE")
	exec("INSERT INTO mindlink_conversations(environment,tenant_id,appkey,owner_id,conversation_id,kind,channel_type,native_target_id,owner_im_id,policy_version,state,members_json) VALUES('dev','list-tenant','list-app','42',?,'owner_avatar_dm',1,?,'42',1,'disabled','[]')", id, target)
	if code, _, _ := RemoveOwnerDM(ctx, id); code == 0 {
		t.Fatal("confirmed deletion without an inbox")
	}
	exec("INSERT INTO conversations(app_key,user_id,target_id,channel_type) VALUES('list-app','42',?,1)", target)
	if code, _, _ := RemoveOwnerDM(bases.CreateRpcCtx("list-app", "another-owner"), id); code == 0 {
		t.Fatal("foreign owner")
	}
	exec("UPDATE mindlink_owner_barriers SET read_enabled=FALSE")
	if code, _, _ := RemoveOwnerDM(ctx, id); code == 0 {
		t.Fatal("revoked owner")
	}
	exec("UPDATE mindlink_owner_barriers SET read_enabled=TRUE")
	for i := 0; i < 2; i++ {
		code, row, changed := RemoveOwnerDM(ctx, id)
		if code != 0 || changed != (i == 0) || row.GetTargetId() != target || row.GetBusiness().GetBusinessId() != id || row.GetIsDelete() != 1 {
			t.Fatal(code, row)
		}
		var hidden bool
		if err := db.QueryRow("SELECT is_deleted FROM conversations WHERE app_key='list-app' AND user_id='42' AND target_id=?", target).Scan(&hidden); err != nil || !hidden {
			t.Fatal(hidden, err)
		}
	}
}
