//go:build integration

package services

import (
	"google.golang.org/protobuf/proto"
	"im-server/commons/bases"
	"im-server/commons/configures"
	"im-server/commons/dbcommons"
	"im-server/commons/pbdefines/pbobjs"
	"strings"
	"testing"
)

func TestOwnerListRequiresNegotiationReadAndMigration(t *testing.T) {
	db, ctx, _ := nativeReadFixture(t)
	id := strings.Repeat("b", 64)
	_, err := db.Exec("INSERT INTO mindlink_conversations(environment,tenant_id,appkey,owner_id,conversation_id,kind,channel_type,native_target_id,owner_im_id,policy_version,state,members_json) VALUES('dev','list-tenant','list-app','42',?,'owner_avatar_dm',1,?,'42',1,'active',?)", id, listAvatar, []byte(`[{"avatar_id":"list-avatar","principal_id":"ma111111111111111111111111111111"}]`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO conversations(app_key,user_id,target_id,channel_type,sub_channel,sort_time,sync_time) VALUES('list-app','42',?,1,'',100,100)", listAvatar); err != nil {
		t.Fatal(err)
	}
	set := func(query string) {
		t.Helper()
		if _, err = db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	check := func(negotiate, ready, visible bool) {
		t.Helper()
		code, page := QryConversationsV2(ctx, &pbobjs.QryConversationsReq{Count: 10, StartTime: 200, OwnerBusinessList: negotiate})
		if code != 0 || page == nil || page.OwnerBusinessList != ready {
			t.Fatalf("list code=%d response=%v", code, page)
		}
		found := false
		for _, r := range page.Conversations {
			if r.TargetId == listAvatar {
				if found || r.Business.GetType() != "owner_avatar_dm" || r.Business.GetBusinessId() != id || len(r.Business.AvatarIds) != 1 || r.Business.AvatarIds[0] != "list-avatar" {
					t.Fatal("invalid owner projection", r)
				}
				found = true
			}
		}
		if found != visible {
			t.Fatalf("owner row visible=%t wanted=%t", found, visible)
		}
	}
	// The shared fixture has sequence 1 in SQL and zero in the protobuf.
	if _, _, err := ownerListRows(ctx, ""); err == nil || err.Error() != "inconsistent native history preview" {
		t.Fatalf("expected preview mismatch before aligning the fixture: %v", err)
	}
	var raw []byte
	if err := db.QueryRow("SELECT msg_body FROM p_hismsgs WHERE app_key='list-app' AND msg_id='list-msg-0'").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var msg pbobjs.DownMsg
	if err := proto.Unmarshal(raw, &msg); err != nil {
		t.Fatal(err)
	}
	msg.MsgSeqNo = 1
	raw, err = proto.Marshal(&msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("UPDATE p_hismsgs SET msg_body=? WHERE app_key='list-app' AND msg_id='list-msg-0'", raw); err != nil {
		t.Fatal(err)
	}
	// Reproduce both an old database and a restart after MySQL committed the ALTER.
	set("ALTER TABLE mindlink_owner_barriers DROP COLUMN list_projection_ready")
	for i := 0; i < 2; i++ {
		set("UPDATE globalconfs SET conf_value='20261122' WHERE conf_key='jimdb_version'")
		if err := dbcommons.Upgrade(); err != nil {
			t.Fatal(err)
		}
		var version string
		if err := db.QueryRow("SELECT conf_value FROM globalconfs WHERE conf_key='jimdb_version'").Scan(&version); err != nil || version != "20261218" {
			t.Fatal("migration version", version, err)
		}
		check(true, true, true)
	}
	set("UPDATE mindlink_owner_barriers SET list_projection_ready=TRUE")
	if _, _, err := ownerListRows(ctx, ""); err != nil {
		t.Fatal(err)
	}
	check(false, false, false)
	check(true, true, true)
	single := &pbobjs.QryConverReq{OwnerBusinessList: true, TargetId: listAvatar, ChannelType: pbobjs.ChannelType_Private}
	if code, row := QryConverV2(ctx, "42", single); code != 0 || row.GetBusiness().GetBusinessId() != id {
		t.Fatal("owner single projection", code, row)
	}
	if code, _ := QryConverV2(ctx, "ordinary-peer", single); code == 0 {
		t.Fatal("foreign single projection")
	}
	for _, enabled := range []bool{false, true} {
		if _, err := db.Exec("UPDATE mindlink_owner_barriers SET write_enabled=?", enabled); err != nil {
			t.Fatal(err)
		}
		rows, ready, err := ownerListRows(ctx, "")
		if err != nil || !ready || len(rows) != 1 || rows[0].Business.ReadOnly == enabled {
			t.Fatal("wrong paused owner projection", enabled, rows, err)
		}
	}
	set("UPDATE mindlink_principals SET state='disabled' WHERE appkey='list-app' AND owner_id='42' AND avatar_id='list-avatar'")
	rows, ready, err := ownerListRows(ctx, listAvatar)
	if err != nil || !ready || len(rows) != 1 || !rows[0].Business.ReadOnly || rows[0].Msg == nil {
		t.Fatal("retired DM lost retained read-only history", rows, err)
	}
	set("UPDATE mindlink_principals SET state='active' WHERE appkey='list-app' AND owner_id='42' AND avatar_id='list-avatar'")
	for i, kind := range []string{"mindlink_group", "avatar_pair_group"} {
		target := []string{"test-home", "test-pair"}[i]
		biz := strings.Repeat([]string{"a", "c"}[i], 64)
		members := []byte(`[{"avatar_id":"first"},{"avatar_id":"second"}]`)
		if _, err := db.Exec("INSERT INTO mindlink_conversations(environment,tenant_id,appkey,owner_id,conversation_id,kind,channel_type,native_target_id,owner_im_id,policy_version,state,members_json) VALUES('dev','list-tenant','list-app','42',?,?,2,?,'42',1,'active',?)", biz, kind, target, members); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO groupmembers(app_key,group_id,member_id) VALUES('list-app',?,'42')", target); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO conversations(app_key,user_id,target_id,channel_type,sub_channel,sort_time,sync_time) VALUES('list-app','42',?,2,'',100,100)", target); err != nil {
			t.Fatal(err)
		}
	}
	request := &pbobjs.QryConversationsReq{Count: 1, OwnerBusinessList: true}
	got := map[string]bool{}
	for pages := 0; ; pages++ {
		if pages > 8 {
			t.Fatal("pagination did not finish")
		}
		code, page := QryConversationsV2(ctx, request)
		if code != 0 || page == nil || len(page.Conversations) != 1 {
			t.Fatal("incomplete owner page", code, page)
		}
		r := page.Conversations[0]
		if got[r.TargetId] {
			t.Fatal("repeated target", r.TargetId)
		}
		got[r.TargetId] = true
		if r.TargetId == "test-pair" && (r.Business.GetType() != "avatar_pair_group" || !r.Business.ReadOnly || r.Msg != nil || r.UnreadCount != 0) {
			t.Fatal("invalid empty pair", r)
		}
		if page.IsFinished {
			break
		}
		if page.OwnerListCursor == "" {
			t.Fatal("missing cursor")
		}
		request.OwnerListCursor = page.OwnerListCursor
	}
	if !got["test-home"] || !got["test-pair"] || !got[listAvatar] || !got["ordinary-peer"] {
		t.Fatal("missing owner targets", got)
	}
	// Pair unread is visible on the individual row and never contributes to the owner total.
	set("UPDATE conversations SET latest_unread_msg_index=3 WHERE target_id='test-pair'")
	set("UPDATE conversations SET latest_unread_msg_index=1 WHERE target_id='test-home'")
	scoped := func(kinds ...string) map[string]int64 {
		t.Helper()
		code, page := QryConversationsV2(ctx, &pbobjs.QryConversationsReq{OwnerBusinessList: true, Count: 20, Kinds: kinds})
		if code != 0 {
			t.Fatal("filtered list", code)
		}
		out := map[string]int64{}
		for _, row := range page.Conversations {
			out[row.TargetId] = row.UnreadCount
		}
		return out
	}
	if pairs := scoped("avatar_pair_group"); len(pairs) != 1 || pairs["test-pair"] != 3 {
		t.Fatal("pair detail", pairs)
	}
	if home := scoped("normal_dm", "mindlink_group"); home["test-home"] != 1 || home["ordinary-peer"] != 3 || len(home) != 3 {
		t.Fatal("multiple kinds", home)
	}
	configures.Config.Mindlink.Enabled = true
	checkTotal := func(want int64) {
		t.Helper()
		code, total := QryTotalUnreadCountV2(ctx, "42", &pbobjs.QryTotalUnreadCountReq{})
		if code != 0 || total == nil || total.TotalCount != want {
			t.Fatalf("total unread: want %d, code=%d response=%v", want, code, total)
		}
	}
	set("UPDATE conversations SET latest_unread_msg_index=2 WHERE channel_type=1")
	set("INSERT INTO mindlink_conversations(environment,tenant_id,appkey,owner_id,conversation_id,kind,channel_type,native_target_id,owner_im_id,policy_version,state,members_json) SELECT environment,tenant_id,appkey,owner_id,REPEAT('d',64),kind,channel_type,'test-pair-2',owner_im_id,policy_version,state,members_json FROM mindlink_conversations WHERE native_target_id='test-pair'")
	set("INSERT INTO groupmembers(app_key,group_id,member_id) VALUES('list-app','test-pair-2','42')")
	set("INSERT INTO conversations(app_key,user_id,target_id,channel_type,latest_unread_msg_index) VALUES('list-app','42','test-pair-2',2,1)")
	checkDot := func(want bool) {
		t.Helper()
		code, page := QryConversationsV2(ctx, &pbobjs.QryConversationsReq{OwnerBusinessList: true, CheckPairUnread: true})
		if code != 0 || page.PairUnread == nil || *page.PairUnread != want || len(page.Conversations) != 0 {
			t.Fatal("folder aggregate", code, page)
		}
	}
	checkDot(true)
	checkTotal(7) // ordinary 4 + home 1 + owner DM 2
	set("UPDATE mindlink_owner_barriers SET list_projection_ready=FALSE")
	checkDot(true)
	checkTotal(7)
	set("UPDATE mindlink_owner_barriers SET read_enabled=FALSE")
	checkDot(false)
	checkTotal(4)
	set("UPDATE mindlink_owner_barriers SET read_enabled=TRUE")
	set("UPDATE conversations SET latest_read_msg_index=latest_unread_msg_index WHERE target_id='test-pair'")
	checkDot(true)
	set("UPDATE conversations SET latest_read_msg_index=latest_unread_msg_index WHERE target_id='test-pair-2'")
	checkDot(false)
	checkTotal(7)
	set("UPDATE mindlink_owner_barriers SET list_projection_ready=TRUE")
	var foreign = bases.CreateRpcCtx("list-app", "ordinary-peer")
	if rows, ready, e := ownerListRows(foreign, ""); e != nil || ready || len(rows) > 0 {
		t.Fatal("foreign owner read", ready, e)
	}
	set("UPDATE conversations SET is_deleted=1 WHERE app_key='list-app'")
	check(true, true, false)
	// The avatar card can resolve a hidden DM, without exposing a preview or unread count.
	if code, row := QryConverV2(ctx, "42", single); code != 0 || row.GetBusiness().GetBusinessId() != id || row.GetMsg() != nil || row.GetUnreadCount() != 0 {
		t.Fatal("hidden DM mapping", code, row)
	}
	if code, _ := QryConverV2(foreign, "ordinary-peer", single); code == 0 {
		t.Fatal("foreign owner resolved a hidden DM")
	}
	set("UPDATE mindlink_owner_barriers SET read_enabled=FALSE")
	check(true, false, false)
}

func TestOwnerListExcludesEmptyOwnerDM(t *testing.T) {
	db, ctx, _ := nativeReadFixture(t)
	var converID string
	if err := db.QueryRow("SELECT conver_id FROM p_hismsgs WHERE app_key='list-app' AND msg_id='list-msg-0'").Scan(&converID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM p_hismsgs"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations(app_key,user_id,target_id,channel_type,sub_channel,sort_time,sync_time) VALUES('list-app','42',?,1,'',100,100)", listAvatar); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("e", 64)
	if _, err := db.Exec("INSERT INTO mindlink_conversations(environment,tenant_id,appkey,owner_id,conversation_id,kind,channel_type,native_target_id,owner_im_id,policy_version,state,members_json) VALUES('dev','list-tenant','list-app','42',?,'owner_avatar_dm',1,?,'42',1,'active',?)", id, listAvatar, []byte(`[{"avatar_id":"list-avatar","principal_id":"ma111111111111111111111111111111"}]`)); err != nil {
		t.Fatal(err)
	}
	rows, ready, err := ownerListRows(ctx, "", "owner_avatar_dm")
	if err != nil || !ready || len(rows) != 0 {
		t.Fatalf("home rows=%v, ready=%t, error=%v", rows, ready, err)
	}
	rows, ready, err = ownerListRows(ctx, listAvatar, "owner_avatar_dm")
	if err != nil || !ready || len(rows) != 1 || rows[0].GetBusiness().GetBusinessId() != id {
		t.Fatalf("explicit lookup rows=%v, ready=%t, error=%v", rows, ready, err)
	}
	if _, err := db.Exec("UPDATE conversations SET latest_msg_id='sent' WHERE app_key='list-app' AND user_id='42' AND target_id=?", listAvatar); err != nil {
		t.Fatal(err)
	}
	rows, ready, err = ownerListRows(ctx, "", "owner_avatar_dm")
	if err != nil || !ready || len(rows) != 1 {
		t.Fatalf("home lost a previously used chat with no visible preview: rows=%v, ready=%t, error=%v", rows, ready, err)
	}
	msg := &pbobjs.DownMsg{MsgId: "sent", SenderId: "42", TargetId: listAvatar, ChannelType: pbobjs.ChannelType_Private, MsgSeqNo: 1, MsgTime: 110}
	body, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO p_hismsgs(app_key,conver_id,sub_channel,sender_id,receiver_id,channel_type,msg_id,msg_body,send_time,msg_seq_no) VALUES('list-app',?,'','42',?,1,'sent',?,110,1)", converID, listAvatar, body); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE conversations SET is_deleted=1 WHERE app_key='list-app' AND user_id='42' AND target_id=?", listAvatar); err != nil {
		t.Fatal(err)
	}
	rows, ready, err = ownerListRows(ctx, "", "owner_avatar_dm")
	if err != nil || !ready || len(rows) != 0 {
		t.Fatalf("home restored a hidden chat from history: rows=%v, ready=%t, error=%v", rows, ready, err)
	}
	code, hidden := QryConverV2(ctx, "42", &pbobjs.QryConverReq{OwnerBusinessList: true, TargetId: listAvatar, ChannelType: pbobjs.ChannelType_Private})
	if code != 0 || hidden.GetBusiness().GetBusinessId() != id || len(hidden.GetBusiness().GetAvatarIds()) != 1 || hidden.GetMsg() != nil {
		t.Fatalf("hidden DM lookup should expose the mapping without a preview: code=%v, row=%v", code, hidden)
	}
	if _, err := db.Exec("DELETE FROM conversations WHERE app_key='list-app' AND user_id='42' AND target_id=?", listAvatar); err != nil {
		t.Fatal(err)
	}
	rows, ready, err = ownerListRows(ctx, "", "owner_avatar_dm")
	if err != nil || !ready || len(rows) != 1 || rows[0].Msg.GetMsgId() != "sent" || rows[0].SortTime != 110 {
		t.Fatalf("home lost durable history before its inbox row was written: rows=%v, ready=%t, error=%v", rows, ready, err)
	}
	if code := delOwnerMindlinkConversation(ctx, "list-app", "42", &pbobjs.Conversation{TargetId: listAvatar, ChannelType: pbobjs.ChannelType_Private}); code != 0 {
		t.Fatal("could not remove a history-only DM", code)
	}
	if _, err := db.Exec("UPDATE mindlink_owner_barriers SET write_enabled=TRUE"); err != nil {
		t.Fatal(err)
	}
	saveOwnerMindlinkConversation(ctx, "list-app", "42", msg)
	rows, ready, err = ownerListRows(ctx, "", "owner_avatar_dm")
	if err != nil || !ready || len(rows) != 0 {
		t.Fatalf("delayed inbox write restored a removed chat: rows=%v, ready=%t, error=%v", rows, ready, err)
	}

}
