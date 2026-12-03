package services

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"
	"im-server/commons/bases"
	"im-server/commons/gmicro/actorsystem"
	"im-server/commons/mindlink"
	"im-server/commons/pbdefines/pbobjs"
	"im-server/services/commonservices"
	msgservices "im-server/services/message/services"
)

type ownerHintAck struct {
	actorsystem.UntypedActor
	result chan bool
}

func (a *ownerHintAck) finish(ok bool) {
	select {
	case a.result <- ok:
	default:
	}
}
func (a *ownerHintAck) OnReceive(_ context.Context, input proto.Message) {
	r, ok := input.(*pbobjs.RpcMessageWraper)
	if !ok || r.RpcMsgType != pbobjs.RpcMsgType_ServerPubAck {
		a.finish(false)
		return
	}
	var status pbobjs.OnlineStatus
	a.finish(proto.Unmarshal(r.AppDataBytes, &status) == nil && status.Type == pbobjs.OnlineType_Online)
}
func (a *ownerHintAck) OnTimeout()                    { a.finish(false) }
func (a *ownerHintAck) CreateInputObj() proto.Message { return &pbobjs.RpcMessageWraper{} }

func SignalMindlinkOwner(ctx context.Context, appkey, owner string, syncTime int64) error {
	if ctx == nil || appkey == "" || owner == "" || syncTime <= 0 {
		return mindlink.ErrInvalidRequest
	}
	ack := &ownerHintAck{result: make(chan bool, 1)}
	rpc := bases.CreateServerPubWraper(bases.CreateRpcCtx(appkey, owner), owner, owner, "ntf", &pbobjs.Notify{Type: pbobjs.NotifyType_Msg, SyncTime: syncTime})
	bases.UnicastRouteWithCallback(rpc, ack, 3*time.Second)
	select {
	case ok := <-ack.result:
		if ok {
			return nil
		}
		return mindlink.ErrNotReady
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SignalAndPushMindlinkOwner delivers an online WS sync hint when the owner is connected,
// and dispatches an authorized mobile push for owner_avatar_dm and mindlink_group
// whenever the owner is offline or has background push enabled (never avatar_pair_group,
// and always honoring undisturb_type).
func SignalAndPushMindlinkOwner(ctx context.Context, note mindlink.OwnerNotification) error {
	err := SignalMindlinkOwner(ctx, note.AppKey, note.OwnerIM, note.SyncTime)
	if err != nil && !errors.Is(err, mindlink.ErrNotReady) {
		return err
	}
	userStatus := msgservices.GetUserStatus(note.AppKey, note.OwnerIM)
	canPush := userStatus == nil || userStatus.CanPush()
	shouldPush := canPush && (errors.Is(err, mindlink.ErrNotReady) || (userStatus != nil && userStatus.OpenPushSwitch()))
	if shouldPush && note.AllowMobilePush && (note.Kind == "mindlink_group" || note.Kind == "owner_avatar_dm") && note.UndisturbType == 0 {
		rpcCtx := bases.CreateRpcCtx(note.AppKey, note.OwnerIM)
		userSettings := commonservices.GetTargetUserSettings(rpcCtx, note.OwnerIM)
		globalUndisturb := userSettings != nil && userSettings.UndisturbObj != nil && userSettings.UndisturbObj.CheckUndisturb(rpcCtx, note.OwnerIM)
		if !globalUndisturb {
			if appInfo, exist := commonservices.GetAppInfo(note.AppKey); exist && appInfo != nil && appInfo.IsOpenPush {
				pushData := buildMindlinkOwnerPushData(note)
				if pushData != nil {
					if userStatus != nil {
						pushData.Badge = userStatus.BadgeIncr()
					}
					pushRpc := bases.CreateServerPubWraper(rpcCtx, note.OwnerIM, note.OwnerIM, "mindlink_push", pushData)
					bases.UnicastRouteWithNoSender(pushRpc)
				}
			}
		}
	}
	// Mark outbox signalled once online hint and/or mobile push is dispatched; durable inboxmsgs serves reconnect sync.
	return nil
}

func buildMindlinkOwnerPushData(note mindlink.OwnerNotification) *pbobjs.PushData {
	if !note.AllowMobilePush || (note.Kind != "mindlink_group" && note.Kind != "owner_avatar_dm") || note.UndisturbType != 0 {
		return nil
	}
	text := mindlinkPushPreview(note.MsgType, note.MsgContent)
	if text == "" {
		return nil
	}
	title := note.SenderName
	groupName := ""
	if note.Kind == "mindlink_group" {
		title = "心灵传输"
		groupName = "心灵传输"
		if note.SenderName != "" {
			text = note.SenderName + ": " + text
		}
	} else if title == "" {
		title = "分身私聊"
	}
	return &pbobjs.PushData{
		Title:       title,
		PushText:    text,
		MsgId:       note.MsgId,
		ChannelType: note.ChannelType,
		ConverId:    note.NativeTargetID,
		SenderName:  note.SenderName,
		GroupName:   groupName,
	}
}

func mindlinkPushPreview(msgType string, content []byte) string {
	switch msgType {
	case "jg:img", "jg:image":
		return "[图片]"
	case "jg:file":
		return "[文件]"
	case "jg:video":
		return "[视频]"
	case "jg:voice":
		return "[语音]"
	}
	var payload struct {
		Content string `json:"content"`
	}
	if len(content) > 0 && json.Unmarshal(content, &payload) == nil {
		trimmed := strings.TrimSpace(payload.Content)
		if trimmed != "" {
			runes := []rune(trimmed)
			if len(runes) > 120 {
				return string(runes[:120]) + "…"
			}
			return trimmed
		}
	}
	return "[新消息]"
}
