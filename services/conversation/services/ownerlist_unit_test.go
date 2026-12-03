package services

import (
	"testing"

	"im-server/commons/pbdefines/pbobjs"
	"im-server/services/conversation/storages/models"
)

func TestFilterNormalConversByKindsPreventsPairLeak(t *testing.T) {
	normal := []*models.Conversation{
		{TargetId: "u1", ChannelType: pbobjs.ChannelType_Private},
		{TargetId: "g1", ChannelType: pbobjs.ChannelType_Group},
		{TargetId: "s1", ChannelType: pbobjs.ChannelType_System},
	}
	if got := filterNormalConversByKinds(normal, []string{"avatar_pair_group"}); len(got) != 0 {
		t.Fatalf("expected 0 normal conversations when querying avatar_pair_group, got %d", len(got))
	}
	if got := filterNormalConversByKinds(normal, []string{"normal_dm", "mindlink_group"}); len(got) != 1 || got[0].TargetId != "u1" {
		t.Fatalf("expected only normal_dm u1, got %+v", got)
	}
	if got := filterNormalConversByKinds(normal, []string{"normal_dm", "normal_group", "system"}); len(got) != 3 {
		t.Fatalf("expected all 3 normal rows, got %d", len(got))
	}
}
