package services

import (
	"testing"

	"im-server/commons/mindlink"
	"im-server/commons/pbdefines/pbobjs"
)

func TestBuildMindlinkOwnerPushDataPolicy(t *testing.T) {
	// Pair conversations must NEVER produce mobile push notifications (§八).
	pairNote := mindlink.OwnerNotification{
		AppKey:          "app1",
		OwnerIM:         "owner1",
		Kind:            "avatar_pair_group",
		NativeTargetID:  "grp_pair",
		ChannelType:     pbobjs.ChannelType_Group,
		MsgId:           "m1",
		MsgType:         "jg:text",
		MsgContent:      []byte(`{"content":"hello"}`),
		SenderName:      "A",
		AllowMobilePush: true,
	}
	if got := buildMindlinkOwnerPushData(pairNote); got != nil {
		t.Fatalf("avatar_pair_group must never push, got %+v", got)
	}

	// Muted mindlink_group must NOT push.
	mutedGroup := mindlink.OwnerNotification{
		AppKey:          "app1",
		OwnerIM:         "owner1",
		Kind:            "mindlink_group",
		NativeTargetID:  "grp_ml",
		ChannelType:     pbobjs.ChannelType_Group,
		MsgId:           "m2",
		MsgType:         "jg:text",
		MsgContent:      []byte(`{"content":"report"}`),
		SenderName:      "分身A",
		UndisturbType:   1,
		AllowMobilePush: true,
	}
	if got := buildMindlinkOwnerPushData(mutedGroup); got != nil {
		t.Fatalf("muted mindlink_group must not push, got %+v", got)
	}

	// Active mindlink_group push.
	mutedGroup.UndisturbType = 0
	gotGroup := buildMindlinkOwnerPushData(mutedGroup)
	if gotGroup == nil || gotGroup.Title != "心灵传输" || gotGroup.PushText != "分身A: report" || gotGroup.ConverId != "grp_ml" {
		t.Fatalf("unexpected group push data: %+v", gotGroup)
	}

	// Active owner_avatar_dm push.
	dm := mindlink.OwnerNotification{
		AppKey:          "app1",
		OwnerIM:         "owner1",
		Kind:            "owner_avatar_dm",
		NativeTargetID:  "ma123",
		ChannelType:     pbobjs.ChannelType_Private,
		MsgId:           "m3",
		MsgType:         "jg:img",
		SenderName:      "助手小王",
		AllowMobilePush: true,
	}
	gotDM := buildMindlinkOwnerPushData(dm)
	if gotDM == nil || gotDM.Title != "助手小王" || gotDM.PushText != "[图片]" || gotDM.ConverId != "ma123" {
		t.Fatalf("unexpected DM push data: %+v", gotDM)
	}
}
