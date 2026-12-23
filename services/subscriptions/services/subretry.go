package services

import (
	"context"
	"fmt"
	"im-server/commons/dbcommons"
	"im-server/commons/tools"
	"im-server/services/commonservices"
	"im-server/services/commonservices/logs"
	"strings"
	"sync"
	"time"
)

const (
	SubRetryStatusPending = 0
	SubRetryStatusDone    = 1
	SubRetryStatusExpired = 2

	subRetryPollInterval = 5 * time.Second
	subRetryBatchLimit   = 50
	subRetryLeaseWindow  = 60 * time.Second
	subRetryMaxAge       = 24 * time.Hour
	subRetryCleanupAge   = 7 * 24 * time.Hour
	subRetryCleanupEvery = time.Hour
)

type SubEventRetry struct {
	ID          int64  `gorm:"column:id;primaryKey;autoIncrement"`
	AppKey      string `gorm:"column:app_key"`
	EventType   string `gorm:"column:event_type"`
	MsgIds      string `gorm:"column:msg_ids"`
	PayloadJson string `gorm:"column:payload_json"`
	RetryCount  int    `gorm:"column:retry_count"`
	NextRetryAt int64  `gorm:"column:next_retry_at"`
	LastError   string `gorm:"column:last_error"`
	Status      int    `gorm:"column:status"`
	CreatedAt   int64  `gorm:"column:created_at"`
	UpdatedAt   int64  `gorm:"column:updated_at"`
}

func (SubEventRetry) TableName() string {
	return "sub_event_retries"
}

type subRetryStore interface {
	Insert(row *SubEventRetry) error
	ListDue(nowUnix int64, limit int) ([]SubEventRetry, error)
	Claim(id int64, expectedNextRetryAt, leaseUntil, nowUnix int64) (bool, error)
	MarkDone(id int64, nowUnix int64) error
	MarkExpired(id int64, lastErr string, nowUnix int64) error
	ScheduleNext(id int64, retryCount int, nextRetryAt int64, lastErr string, nowUnix int64) error
	DeleteOld(cutoffUnix int64) error
}

type gormSubRetryStore struct{}

func (gormSubRetryStore) Insert(row *SubEventRetry) error {
	db := dbcommons.GetDb()
	if db == nil {
		return nil
	}
	return db.Create(row).Error
}

func (gormSubRetryStore) ListDue(nowUnix int64, limit int) ([]SubEventRetry, error) {
	db := dbcommons.GetDb()
	if db == nil {
		return nil, nil
	}
	var rows []SubEventRetry
	err := db.Where("status = ? AND next_retry_at <= ?", SubRetryStatusPending, nowUnix).
		Order("next_retry_at ASC, id ASC").
		Limit(limit).
		Find(&rows).Error
	return rows, err
}

func (gormSubRetryStore) Claim(id int64, expectedNextRetryAt, leaseUntil, nowUnix int64) (bool, error) {
	db := dbcommons.GetDb()
	if db == nil {
		return false, nil
	}
	res := db.Model(&SubEventRetry{}).
		Where("id = ? AND status = ? AND next_retry_at = ?", id, SubRetryStatusPending, expectedNextRetryAt).
		Updates(map[string]interface{}{
			"next_retry_at": leaseUntil,
			"updated_at":    nowUnix,
		})
	return res.RowsAffected == 1, res.Error
}

func (gormSubRetryStore) MarkDone(id int64, nowUnix int64) error {
	db := dbcommons.GetDb()
	if db == nil {
		return nil
	}
	return db.Model(&SubEventRetry{}).Where("id = ? AND status = ?", id, SubRetryStatusPending).
		Updates(map[string]interface{}{
			"status":     SubRetryStatusDone,
			"last_error": "",
			"updated_at": nowUnix,
		}).Error
}

func (gormSubRetryStore) MarkExpired(id int64, lastErr string, nowUnix int64) error {
	db := dbcommons.GetDb()
	if db == nil {
		return nil
	}
	return db.Model(&SubEventRetry{}).Where("id = ? AND status = ?", id, SubRetryStatusPending).
		Updates(map[string]interface{}{
			"status":     SubRetryStatusExpired,
			"last_error": truncateString(lastErr, 512),
			"updated_at": nowUnix,
		}).Error
}

func (gormSubRetryStore) ScheduleNext(id int64, retryCount int, nextRetryAt int64, lastErr string, nowUnix int64) error {
	db := dbcommons.GetDb()
	if db == nil {
		return nil
	}
	return db.Model(&SubEventRetry{}).Where("id = ? AND status = ?", id, SubRetryStatusPending).
		Updates(map[string]interface{}{
			"retry_count":   retryCount,
			"next_retry_at": nextRetryAt,
			"last_error":    truncateString(lastErr, 512),
			"updated_at":    nowUnix,
		}).Error
}

func (gormSubRetryStore) DeleteOld(cutoffUnix int64) error {
	db := dbcommons.GetDb()
	if db == nil {
		return nil
	}
	return db.Where("status IN ? AND updated_at < ?", []int{SubRetryStatusDone, SubRetryStatusExpired}, cutoffUnix).
		Delete(&SubEventRetry{}).Error
}

var (
	activeSubRetryStore  subRetryStore = gormSubRetryStore{}
	subRetryNotifyFunc                 = notify
	subRetryAppInfoFunc                = commonservices.GetAppInfo

	subRetryMu      sync.Mutex
	subRetryCancel  context.CancelFunc
	subRetryRunning bool
)

func subRetryBackoff(retryCount int) time.Duration {
	schedule := []time.Duration{
		5 * time.Second,
		15 * time.Second,
		30 * time.Second,
		1 * time.Minute,
		5 * time.Minute,
		15 * time.Minute,
	}
	if retryCount <= 0 {
		return schedule[0]
	}
	if retryCount >= len(schedule) {
		return schedule[len(schedule)-1]
	}
	return schedule[retryCount]
}

func truncateString(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}

func buildSubHeaders(appKey, appSecret string, now time.Time) map[string]string {
	nonce := tools.RandStr(8)
	tsStr := fmt.Sprintf("%d", now.UnixMilli())
	return map[string]string{
		"Content-Type": "application/json",
		"appkey":       appKey,
		"nonce":        nonce,
		"timestamp":    tsStr,
		"signature":    tools.SHA1(fmt.Sprintf("%s%s%s", appSecret, nonce, tsStr)),
	}
}

func EnqueueSubEventRetry(ctx context.Context, appKey, eventType string, msgIds []string, payloadJSON, errMsg string) {
	now := time.Now()
	nowUnix := now.Unix()
	row := &SubEventRetry{
		AppKey:      truncateString(appKey, 64),
		EventType:   truncateString(eventType, 32),
		MsgIds:      truncateString(strings.Join(msgIds, ","), 1024),
		PayloadJson: payloadJSON,
		RetryCount:  0,
		NextRetryAt: now.Add(subRetryBackoff(0)).Unix(),
		LastError:   truncateString(errMsg, 512),
		Status:      SubRetryStatusPending,
		CreatedAt:   nowUnix,
		UpdatedAt:   nowUnix,
	}
	if err := activeSubRetryStore.Insert(row); err != nil {
		logs.WithContext(ctx).Errorf("enqueue sub event retry failed: appkey=%s msg_ids=%s err=%v", appKey, row.MsgIds, err)
	}
}

func ProcessSubEventRetries(ctx context.Context, now time.Time) int {
	nowUnix := now.Unix()
	rows, err := activeSubRetryStore.ListDue(nowUnix, subRetryBatchLimit)
	if err != nil {
		logs.WithContext(ctx).Errorf("list sub event retries failed: err=%v", err)
		return 0
	}
	processed := 0
	leaseUntil := now.Add(subRetryLeaseWindow).Unix()
	for _, row := range rows {
		if ctx.Err() != nil {
			return processed
		}
		claimed, claimErr := activeSubRetryStore.Claim(row.ID, row.NextRetryAt, leaseUntil, nowUnix)
		if claimErr != nil {
			logs.WithContext(ctx).Errorf("claim sub event retry failed: id=%d err=%v", row.ID, claimErr)
			continue
		}
		if !claimed {
			continue
		}
		processed++
		if nowUnix-row.CreatedAt >= int64(subRetryMaxAge.Seconds()) {
			msg := "retry window exceeded (24h)"
			if row.LastError != "" {
				msg = msg + ": " + row.LastError
			}
			_ = activeSubRetryStore.MarkExpired(row.ID, msg, nowUnix)
			logs.WithContext(ctx).Errorf("sub event retry expired: id=%d appkey=%s msg_ids=%s retries=%d", row.ID, row.AppKey, row.MsgIds, row.RetryCount)
			continue
		}
		appInfo, ok := subRetryAppInfoFunc(row.AppKey)
		if !ok || appInfo == nil || appInfo.EventSubConfigObj == nil || appInfo.EventSubConfigObj.EventSubUrl == "" {
			nextCount := row.RetryCount + 1
			nextAt := now.Add(subRetryBackoff(nextCount)).Unix()
			_ = activeSubRetryStore.ScheduleNext(row.ID, nextCount, nextAt, "missing event_sub_url", nowUnix)
			continue
		}
		headers := buildSubHeaders(row.AppKey, appInfo.AppSecret, now)
		if err := subRetryNotifyFunc(appInfo.EventSubConfigObj.EventSubUrl, headers, row.PayloadJson); err != nil {
			nextCount := row.RetryCount + 1
			nextAt := now.Add(subRetryBackoff(nextCount)).Unix()
			_ = activeSubRetryStore.ScheduleNext(row.ID, nextCount, nextAt, err.Error(), nowUnix)
			logs.WithContext(ctx).Errorf("sub event retry failed: id=%d appkey=%s msg_ids=%s retry=%d next_in=%s err=%v",
				row.ID, row.AppKey, row.MsgIds, nextCount, subRetryBackoff(nextCount), err)
			continue
		}
		if err := activeSubRetryStore.MarkDone(row.ID, nowUnix); err != nil {
			logs.WithContext(ctx).Errorf("sub event retry mark done failed: id=%d err=%v", row.ID, err)
			continue
		}
		logs.WithContext(ctx).Infof("sub event retry succeeded: id=%d appkey=%s msg_ids=%s retries=%d", row.ID, row.AppKey, row.MsgIds, row.RetryCount+1)
	}
	return processed
}

func StartSubRetryLoop() {
	subRetryMu.Lock()
	if subRetryRunning {
		subRetryMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	subRetryCancel = cancel
	subRetryRunning = true
	subRetryMu.Unlock()

	go func() {
		ticker := time.NewTicker(subRetryPollInterval)
		cleanupTicker := time.NewTicker(subRetryCleanupEvery)
		defer ticker.Stop()
		defer cleanupTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				ProcessSubEventRetries(ctx, now)
			case now := <-cleanupTicker.C:
				cutoff := now.Add(-subRetryCleanupAge).Unix()
				if err := activeSubRetryStore.DeleteOld(cutoff); err != nil {
					logs.WithContext(ctx).Errorf("cleanup sub event retries failed: err=%v", err)
				}
			}
		}
	}()
}

func StopSubRetryLoop() {
	subRetryMu.Lock()
	if !subRetryRunning {
		subRetryMu.Unlock()
		return
	}
	subRetryCancel()
	subRetryCancel = nil
	subRetryRunning = false
	subRetryMu.Unlock()
}
