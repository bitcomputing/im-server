package mindlink

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"im-server/commons/pbdefines/pbobjs"
)

func historyContent(down *pbobjs.DownMsg) (HistoryMessage, error) {
	var empty HistoryMessage
	var content struct {
		Content string         `json:"content"`
		Name    string         `json:"name,omitempty"`
		Size    uint64         `json:"size,omitempty"`
		Assets  []MessageAsset `json:"assets,omitempty"`
		ReplyTo string         `json:"reply_to,omitempty"`
		Extra   string         `json:"extra,omitempty"`
	}
	if down == nil || json.Unmarshal(down.MsgContent, &content) != nil || !utf8.ValidString(content.Content) || len(content.Content) > 65536 || content.ReplyTo != "" && !validMessageAssetID(content.ReplyTo) {
		return empty, ErrUnknownResult
	}
	replyTo := content.ReplyTo
	if replyTo == "" && down.ReferMsg != nil && validMessageAssetID(down.ReferMsg.MsgId) {
		replyTo = down.ReferMsg.MsgId
	}
	result := HistoryMessage{Text: content.Content, ReplyTo: replyTo}
	if down.MsgType == "jg:text" {
		if len(content.Assets) != 0 {
			return empty, ErrUnknownResult
		}
		return result, nil
	}
	normalizedType := down.MsgType
	if normalizedType == "jg:img" {
		normalizedType = "jg:image"
	}
	if normalizedType != "jg:image" && normalizedType != "jg:file" && normalizedType != "jg:video" {
		// Gracefully preserve other native IM message types (e.g. jg:voice) instead of breaking the whole history page.
		if result.Text == "" {
			if down.MsgType == "jg:voice" {
				result.Text = "[语音]"
			} else {
				result.Text = "[消息]"
			}
		}
		return result, nil
	}
	// Native IM media messages (uploaded via normal uploadApi) omit Mindlink's "assets" field
	// entirely (whereas Mindlink messages carry an explicit "assets" key). Accept native media
	// safely without exposing raw storage URLs; explicit null/empty "assets" remain rejected.
	if content.Assets == nil && !jsonHasKey(down.MsgContent, "assets") {
		fileID := extractNativeExtraFileID(content.Extra)
		result.ContentType = strings.TrimPrefix(normalizedType, "jg:")
		if fileID != "" {
			name := content.Name
			if name == "" {
				name = fileID
			}
			result.Assets = []MessageAsset{{FileID: fileID, Name: name, Size: content.Size}}
		}
		if result.Text == "" && content.Name != "" {
			result.Text = content.Name
		}
		return result, nil
	}
	ids := make([]string, len(content.Assets))
	for i, asset := range content.Assets {
		ids[i] = asset.FileID
	}
	if !validMessageAssets(&MessageSendRequest{MessageType: normalizedType, AssetIDs: ids, Assets: content.Assets}) {
		return empty, ErrUnknownResult
	}
	// Decode Mindlink media strictly so storage locations cannot become owner-visible history.
	if DecodeStrictObject(down.MsgContent, &content, []string{"content", "assets"}) != nil {
		return empty, ErrUnknownResult
	}
	result.ContentType, result.Assets = strings.TrimPrefix(normalizedType, "jg:"), content.Assets
	return result, nil
}

func jsonHasKey(raw []byte, key string) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	_, ok := fields[key]
	return ok
}

func extractNativeExtraFileID(raw string) string {
	if raw == "" {
		return ""
	}
	var obj struct {
		FileID string `json:"file_id"`
	}
	if json.Unmarshal([]byte(raw), &obj) == nil && validMessageAssetID(obj.FileID) {
		return obj.FileID
	}
	return ""
}
