package mindlink

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"

	"google.golang.org/protobuf/proto"
	"im-server/commons/pbdefines/pbobjs"
)

// OwnerNotification carries verified owner delivery metadata for online WS hints
// and authorized offline mobile pushes (strictly disabled for avatar_pair_group).
type OwnerNotification struct {
	AppKey          string
	OwnerIM         string
	SyncTime        int64
	Kind            string
	NativeTargetID  string
	ChannelType     pbobjs.ChannelType
	MsgId           string
	MsgType         string
	MsgContent      []byte
	SenderName      string
	IsSend          bool
	UndisturbType   int32
	AllowMobilePush bool
}

// SignalOwnerInbox sends a payload-free synchronization hint. A routing receipt
// is not a client delivery receipt; messages remain in the durable inbox.
func (h *PolicyHTTP) SignalOwnerInbox(ctx context.Context, id string, signal func(context.Context, string, string, int64) error) error {
	if signal == nil {
		return ErrNotReady
	}
	return h.SignalOwnerInboxWithPush(ctx, id, func(ctx context.Context, note OwnerNotification) error {
		return signal(ctx, note.AppKey, note.OwnerIM, note.SyncTime)
	})
}

func (h *PolicyHTTP) SignalOwnerInboxWithPush(ctx context.Context, id string, signal func(context.Context, OwnerNotification) error) error {
	if h == nil || h.db == nil || h.verifier == nil || ctx == nil || signal == nil {
		return ErrNotReady
	}
	if !isLowerHex(id, 64) {
		return ErrInvalidRequest
	}
	tx, err := h.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var issuer, operation, state string
	var body, nativeRaw, receiptRaw, binding, hash []byte
	err = tx.QueryRowContext(ctx, `SELECT q.issuer,q.operation_id,q.state,q.request_body,q.native_binding,o.result_json,o.binding_json,o.binding_hash FROM mindlink_message_outbox q JOIN mindlink_operations o ON o.issuer=q.issuer AND o.operation_id=q.operation_id WHERE q.outbox_id=? FOR UPDATE`, id).Scan(&issuer, &operation, &state, &body, &nativeRaw, &receiptRaw, &binding, &hash)
	if err != nil {
		return err
	}
	if state == "signalled" {
		return nil
	}
	if state != "inboxed" && state != "quiet" {
		return ErrNotReady
	}
	var c Claims
	var native MessageNativeBinding
	digest := sha256.Sum256(binding)
	if !bytes.Equal(digest[:], hash) || json.Unmarshal(binding, &c) != nil || json.Unmarshal(nativeRaw, &native) != nil || c.Issuer != issuer || c.OperationID != operation || messageOutboxID(c) != id {
		return ErrUnknownResult
	}
	if !h.verifier.trustsMessageOperation(c) {
		return ErrForbidden
	}
	receipt, err := h.verifier.validateOutboxResult(&Authorization{verifier: h.verifier, claims: c, body: body}, receiptRaw, native)
	if err != nil {
		return err
	}
	var readable bool
	if err = tx.QueryRowContext(ctx, `SELECT read_enabled FROM mindlink_owner_barriers WHERE environment=? AND tenant_id=? AND appkey=? AND owner_id=? FOR UPDATE`, c.Environment, c.TenantID, c.AppKey, c.OwnerID).Scan(&readable); err != nil {
		return err
	}
	if !readable {
		return ErrForbidden
	}
	p, err := committedMessagePolicy(ctx, tx, c, body, native)
	if err != nil {
		return err
	}
	if c.OperationType == OperationStationStopped {
		if p.kind != "mindlink_group" || native.SenderPrincipalID != p.ownerIM {
			return ErrUnknownResult
		}
		if err := h.verifier.validateStationStopOriginal(ctx, tx, c, receiptRaw); err != nil {
			return err
		}
	}
	isSend := native.SenderPrincipalID == p.ownerIM
	box := "inboxmsgs"
	if isSend {
		box = "sendboxmsgs"
	}
	var position sql.NullInt64
	var msgBody []byte
	err = tx.QueryRowContext(ctx, `SELECT send_time,msg_body FROM `+box+` WHERE app_key=? AND BINARY user_id=? AND BINARY target_id=? AND BINARY msg_id=? AND channel_type=? ORDER BY send_time DESC LIMIT 1`, c.AppKey, p.ownerIM, p.native, receipt.MessageID, native.ChannelType).Scan(&position, &msgBody)
	if err == sql.ErrNoRows {
		return ErrNotReady
	}
	if err != nil {
		return err
	}
	if !position.Valid || position.Int64 <= 0 {
		return ErrNotReady
	}
	if p.kind != "avatar_pair_group" && p.kind != "mindlink_group" && p.kind != "owner_avatar_dm" {
		return ErrNotReady
	}
	if state == "quiet" && p.kind != "avatar_pair_group" {
		return ErrUnknownResult
	}
	note := OwnerNotification{
		AppKey:         c.AppKey,
		OwnerIM:        p.ownerIM,
		SyncTime:       position.Int64,
		Kind:           p.kind,
		NativeTargetID: p.native,
		ChannelType:    pbobjs.ChannelType(native.ChannelType),
		MsgId:          receipt.MessageID,
		IsSend:         isSend,
	}
	if p.kind == "mindlink_group" || p.kind == "owner_avatar_dm" {
		var down pbobjs.DownMsg
		if len(msgBody) > 0 && proto.Unmarshal(msgBody, &down) == nil {
			note.MsgType = down.MsgType
			note.MsgContent = down.MsgContent
			note.UndisturbType = down.UndisturbType
		}
		var currentUndisturb int32
		if err = tx.QueryRowContext(ctx, `SELECT undisturb_type FROM conversations WHERE app_key=? AND BINARY user_id=BINARY ? AND BINARY target_id=BINARY ? AND channel_type=? AND sub_channel=''`, c.AppKey, p.ownerIM, p.native, native.ChannelType).Scan(&currentUndisturb); err == nil && currentUndisturb != 0 {
			note.UndisturbType = currentUndisturb
		}
		if c.OperationType == OperationStationStopped {
			note.SenderName = "基站"
			note.AllowMobilePush = note.UndisturbType == 0
		} else if !isSend {
			var senderName string
			_ = tx.QueryRowContext(ctx, `SELECT nickname FROM users WHERE app_key=? AND BINARY user_id=BINARY ?`, c.AppKey, native.SenderPrincipalID).Scan(&senderName)
			note.SenderName = senderName
			note.AllowMobilePush = note.UndisturbType == 0
		}
	}
	// Silent pairs still need SDK synchronization; they never push or count.
	if err = signal(ctx, note); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE mindlink_message_outbox SET state='signalled' WHERE outbox_id=? AND state IN ('inboxed','quiet')`, id); err != nil {
		return err
	}
	return tx.Commit()
}

func (h *PolicyHTTP) DrainOwnerNotifications(ctx context.Context, after string, signal func(context.Context, string, string, int64) error) (string, error) {
	if signal == nil {
		return after, ErrNotReady
	}
	return h.DrainOwnerNotificationsWithPush(ctx, after, func(ctx context.Context, note OwnerNotification) error {
		return signal(ctx, note.AppKey, note.OwnerIM, note.SyncTime)
	})
}

func (h *PolicyHTTP) DrainOwnerNotificationsWithPush(ctx context.Context, after string, signal func(context.Context, OwnerNotification) error) (string, error) {
	if h == nil || h.db == nil || h.verifier == nil || ctx == nil || signal == nil {
		return after, ErrNotReady
	}
	if after != "" && !isLowerHex(after, 64) {
		return after, ErrInvalidRequest
	}
	rows, err := h.db.QueryContext(ctx, `SELECT outbox_id FROM mindlink_message_outbox WHERE state IN ('inboxed','quiet') AND outbox_id>? ORDER BY outbox_id LIMIT 32`, after)
	if err != nil {
		return after, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return after, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return after, err
	}
	if len(ids) == 0 {
		return "", nil
	}
	var failed error
	for _, id := range ids {
		if err = h.SignalOwnerInboxWithPush(ctx, id, signal); err != nil {
			failed = ErrUnknownResult
		}
	}
	return ids[len(ids)-1], failed
}
