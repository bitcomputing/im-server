//go:build integration

package services

import (
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"im-server/commons/bases"
	"im-server/commons/pbdefines/pbobjs"
)

func TestOwnerPairReadAdvancesOnlyDisplayedMessages(t *testing.T) {
	db, ctx, _ := nativeReadFixture(t)
	id := strings.Repeat("e", 64)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE mindlink_owner_barriers SET list_projection_ready=TRUE")
	exec("INSERT INTO mindlink_conversations(environment,tenant_id,appkey,owner_id,conversation_id,kind,channel_type,native_target_id,owner_im_id,policy_version,state,members_json) VALUES('dev','list-tenant','list-app','42',?,'avatar_pair_group',2,'pair-sdk','42',1,'active','[]')", id)
	exec("INSERT INTO groupmembers(app_key,group_id,member_id) VALUES('list-app','pair-sdk','42')")
	exec("INSERT INTO conversations(app_key,user_id,target_id,channel_type,latest_unread_msg_index) VALUES('list-app','42','pair-sdk',2,2)")
	for i := int64(1); i <= 2; i++ {
		mid := strconv.FormatInt(i, 10)
		body, err := proto.Marshal(&pbobjs.DownMsg{MsgId: mid, TargetId: "pair-sdk", ChannelType: 2, MsgSeqNo: i + 20, UnreadIndex: i})
		if err != nil {
			t.Fatal(err)
		}
		exec("INSERT INTO g_hismsgs(app_key,conver_id,msg_id,msg_seq_no,send_time,msg_body) VALUES('list-app','pair-sdk',?,?,?,?)", mid, i+20, i, body)
		exec("INSERT INTO inboxmsgs(app_key,user_id,target_id,channel_type,msg_id,msg_body) VALUES('list-app','42','pair-sdk',2,?,?)", mid, body)
		exec("UPDATE conversations SET latest_msg=? WHERE target_id='pair-sdk'", body)
	}
	req := &pbobjs.OwnerPairReadReq{ConversationId: id, SeenSeq: "21"}
	if code, _, _ := SetOwnerPairRead(bases.CreateRpcCtx("list-app", "ordinary-peer"), req); code == 0 {
		t.Fatal("foreign owner")
	}
	for _, step := range []struct {
		pos          string
		index        int64
		changed, dot bool
	}{
		{"21", 1, true, true}, {"21", 1, false, true}, {"22", 2, true, false}, {"21", 2, false, false},
	} {
		req.SeenSeq = step.pos
		code, receipt, changed := SetOwnerPairRead(ctx, req)
		if code != 0 || changed != step.changed || receipt.ReadIndex != step.index || receipt.SeenSeq != strconv.FormatInt(20+step.index, 10) || receipt.ConversationId != id || receipt.GroupId != "pair-sdk" {
			t.Fatalf("read %s: code=%d receipt=%v changed=%t", step.pos, code, receipt, changed)
		}
		if dot, e := ownerPairUnread(ctx); e != nil || dot != step.dot {
			t.Fatalf("folder dot=%t err=%v", dot, e)
		}
	}
	req.SeenSeq = "23"
	if code, _, _ := SetOwnerPairRead(ctx, req); code == 0 {
		t.Fatal("acknowledged a future position")
	}
	req.SeenSeq = "21"
	exec("UPDATE mindlink_conversations SET kind='mindlink_group' WHERE conversation_id=?", id)
	if code, _, _ := SetOwnerPairRead(ctx, req); code == 0 {
		t.Fatal("accepted another conversation kind")
	}
	exec("UPDATE mindlink_conversations SET kind='avatar_pair_group' WHERE conversation_id=?", id)
	exec("UPDATE mindlink_owner_barriers SET read_enabled=FALSE")
	if code, _, _ := SetOwnerPairRead(ctx, req); code == 0 {
		t.Fatal("accepted a revoked read grant")
	}
}
