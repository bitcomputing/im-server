package mindlink

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
)

type ReadBinding struct {
	AppKey, RequesterID, TargetID, Kind string
	ChannelType                         int32
	Members                             []string
}

func readBinding(ctx context.Context, tx *sql.Tx, c Claims) (ReadBinding, error) {
	original := c
	original.OperationType = OperationConversationEnsure
	if err := authorizeOperationRead(ctx, tx, c, original); err != nil {
		return ReadBinding{}, err
	}
	p, err := lockPolicyConversation(ctx, tx, c)
	if err != nil {
		return ReadBinding{}, err
	}
	b := ReadBinding{AppKey: c.AppKey, RequesterID: p.ownerIM, TargetID: p.native, Kind: p.kind, ChannelType: 2, Members: []string{p.ownerIM}}
	switch p.kind {
	case "owner_avatar_dm":
		b.ChannelType = 1
	case "mindlink_group", "avatar_pair_group":
	default:
		return b, ErrNotReady
	}
	var raw []byte
	if err = tx.QueryRowContext(ctx, "SELECT members_json FROM mindlink_conversations WHERE appkey=? AND conversation_id=?", c.AppKey, c.TargetID).Scan(&raw); err != nil {
		return b, ErrUnknownResult
	}
	var members []ConversationMember
	if json.Unmarshal(raw, &members) != nil || members == nil || b.RequesterID == "" || b.TargetID == "" {
		return b, ErrNotReady
	}
	for _, m := range members {
		if m.PrincipalID == "" {
			return b, ErrNotReady
		}
		b.Members = append(b.Members, m.PrincipalID)
	}
	sort.Strings(b.Members)
	for i := 1; i < len(b.Members); i++ {
		if b.Members[i-1] == b.Members[i] {
			return b, ErrNotReady
		}
	}
	return b, nil
}
