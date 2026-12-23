package services

import (
	"context"
	"fmt"
	imlogs "im-server/commons/logs"
	"im-server/services/commonservices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func init() {
	imlogs.InitLogs()
}

type memSubRetryStore struct {
	mu     sync.Mutex
	nextID int64
	rows   map[int64]*SubEventRetry
}

func newMemSubRetryStore() *memSubRetryStore {
	return &memSubRetryStore{nextID: 1, rows: make(map[int64]*SubEventRetry)}
}

func (m *memSubRetryStore) Insert(row *SubEventRetry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *row
	cp.ID = m.nextID
	m.nextID++
	m.rows[cp.ID] = &cp
	row.ID = cp.ID
	return nil
}

func (m *memSubRetryStore) ListDue(nowUnix int64, limit int) ([]SubEventRetry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []SubEventRetry
	for _, r := range m.rows {
		if r.Status == SubRetryStatusPending && r.NextRetryAt <= nowUnix {
			out = append(out, *r)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (m *memSubRetryStore) Claim(id int64, expectedNextRetryAt, leaseUntil, nowUnix int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[id]
	if !ok || r.Status != SubRetryStatusPending || r.NextRetryAt != expectedNextRetryAt {
		return false, nil
	}
	r.NextRetryAt = leaseUntil
	r.UpdatedAt = nowUnix
	return true, nil
}

func (m *memSubRetryStore) MarkDone(id int64, nowUnix int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.rows[id]; ok && r.Status == SubRetryStatusPending {
		r.Status = SubRetryStatusDone
		r.LastError = ""
		r.UpdatedAt = nowUnix
	}
	return nil
}

func (m *memSubRetryStore) MarkExpired(id int64, lastErr string, nowUnix int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.rows[id]; ok && r.Status == SubRetryStatusPending {
		r.Status = SubRetryStatusExpired
		r.LastError = lastErr
		r.UpdatedAt = nowUnix
	}
	return nil
}

func (m *memSubRetryStore) ScheduleNext(id int64, retryCount int, nextRetryAt int64, lastErr string, nowUnix int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r, ok := m.rows[id]; ok && r.Status == SubRetryStatusPending {
		r.RetryCount = retryCount
		r.NextRetryAt = nextRetryAt
		r.LastError = lastErr
		r.UpdatedAt = nowUnix
	}
	return nil
}

func (m *memSubRetryStore) DeleteOld(cutoffUnix int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, r := range m.rows {
		if (r.Status == SubRetryStatusDone || r.Status == SubRetryStatusExpired) && r.UpdatedAt < cutoffUnix {
			delete(m.rows, id)
		}
	}
	return nil
}

func TestSubEventRetryLifecycle(t *testing.T) {
	store := newMemSubRetryStore()
	origStore := activeSubRetryStore
	origNotify := subRetryNotifyFunc
	origAppInfo := subRetryAppInfoFunc
	defer func() {
		activeSubRetryStore = origStore
		subRetryNotifyFunc = origNotify
		subRetryAppInfoFunc = origAppInfo
	}()

	activeSubRetryStore = store
	subRetryAppInfoFunc = func(appKey string) (*commonservices.AppInfo, bool) {
		return &commonservices.AppInfo{
			AppKey:    appKey,
			AppSecret: "test-secret",
			EventSubConfigObj: &commonservices.EventSubConfigObj{
				EventSubUrl: "http://internal-biz/api/im/subscription",
			},
		}, true
	}

	// Enqueue a failed subscription event (simulating WAF 405 block).
	payload := `{"event_type":"message","payload":[{"msg_id":"msg-1449","msg_content":"it's ok -- see you"}]}`
	base := time.Now()
	EnqueueSubEventRetry(context.Background(), "app1", "message", []string{"msg-1449"}, payload, "code:405 waf blocked")
	if len(store.rows) != 1 {
		t.Fatalf("expected 1 enqueued row, got %d", len(store.rows))
	}

	// Attempt 1: still blocked (405) -> remains pending with backoff.
	var firstTS string
	subRetryNotifyFunc = func(url string, headers map[string]string, body string) error {
		firstTS = headers["timestamp"]
		if body != payload {
			t.Fatalf("unexpected payload: %s", body)
		}
		return fmt.Errorf("msg sub failed: code:405")
	}
	t1 := base.Add(10 * time.Second)
	if n := ProcessSubEventRetries(context.Background(), t1); n != 1 {
		t.Fatalf("expected 1 processed row, got %d", n)
	}
	row := store.rows[1]
	if row.Status != SubRetryStatusPending || row.RetryCount != 1 {
		t.Fatalf("expected pending retry_count=1, got status=%d retry_count=%d", row.Status, row.RetryCount)
	}
	if row.NextRetryAt != t1.Add(15*time.Second).Unix() {
		t.Fatalf("unexpected next_retry_at: got %d want %d", row.NextRetryAt, t1.Add(15*time.Second).Unix())
	}

	// Attempt 2: WAF whitelisted (200 OK) -> fresh timestamp header & marked done.
	var secondTS string
	delivered := 0
	subRetryNotifyFunc = func(url string, headers map[string]string, body string) error {
		secondTS = headers["timestamp"]
		delivered++
		return nil
	}
	t2 := t1.Add(20 * time.Second)
	if n := ProcessSubEventRetries(context.Background(), t2); n != 1 {
		t.Fatalf("expected 1 processed row, got %d", n)
	}
	if delivered != 1 || secondTS == "" || secondTS == firstTS {
		t.Fatalf("expected fresh delivery, delivered=%d firstTS=%s secondTS=%s", delivered, firstTS, secondTS)
	}
	if store.rows[1].Status != SubRetryStatusDone {
		t.Fatalf("expected done status, got %d", store.rows[1].Status)
	}

	// Attempt 3: already done -> never re-delivered.
	if n := ProcessSubEventRetries(context.Background(), t2.Add(time.Minute)); n != 0 || delivered != 1 {
		t.Fatalf("done row must not be re-delivered: n=%d delivered=%d", n, delivered)
	}
}

func TestSubEventRetryExpiresAfter24Hours(t *testing.T) {
	store := newMemSubRetryStore()
	origStore := activeSubRetryStore
	origNotify := subRetryNotifyFunc
	defer func() {
		activeSubRetryStore = origStore
		subRetryNotifyFunc = origNotify
	}()
	activeSubRetryStore = store

	called := 0
	subRetryNotifyFunc = func(url string, headers map[string]string, body string) error {
		called++
		return nil
	}

	created := time.Now().Add(-25 * time.Hour)
	_ = store.Insert(&SubEventRetry{
		AppKey:      "app1",
		EventType:   "message",
		MsgIds:      "msg-old",
		PayloadJson: `{"event_type":"message"}`,
		RetryCount:  5,
		NextRetryAt: created.Add(time.Minute).Unix(),
		LastError:   "code:502",
		Status:      SubRetryStatusPending,
		CreatedAt:   created.Unix(),
		UpdatedAt:   created.Unix(),
	})

	if n := ProcessSubEventRetries(context.Background(), time.Now()); n != 1 {
		t.Fatalf("expected 1 expired row processed, got %d", n)
	}
	if called != 0 {
		t.Fatalf("expired row must not call notify, called=%d", called)
	}
	if store.rows[1].Status != SubRetryStatusExpired {
		t.Fatalf("expected expired status, got %d", store.rows[1].Status)
	}
}

func TestTruncateStringPreservesUTF8(t *testing.T) {
	chineseErr := strings.Repeat("订阅持久化失败", 100) // 700 runes, 2100 bytes
	got := truncateString(chineseErr, 512)
	if !utf8.ValidString(got) {
		t.Fatalf("truncated string is not valid UTF-8")
	}
	if len([]rune(got)) != 512 {
		t.Fatalf("expected 512 runes, got %d", len([]rune(got)))
	}
}

func TestSubEventRetryClaimPreventsDuplicateSend(t *testing.T) {
	store := newMemSubRetryStore()
	origStore := activeSubRetryStore
	origNotify := subRetryNotifyFunc
	origAppInfo := subRetryAppInfoFunc
	defer func() {
		activeSubRetryStore = origStore
		subRetryNotifyFunc = origNotify
		subRetryAppInfoFunc = origAppInfo
	}()
	activeSubRetryStore = store
	subRetryAppInfoFunc = func(appKey string) (*commonservices.AppInfo, bool) {
		return &commonservices.AppInfo{
			AppKey:    appKey,
			AppSecret: "secret",
			EventSubConfigObj: &commonservices.EventSubConfigObj{
				EventSubUrl: "http://internal-biz/api/im/subscription",
			},
		}, true
	}

	now := time.Now()
	_ = store.Insert(&SubEventRetry{
		AppKey:      "app1",
		EventType:   "message",
		MsgIds:      "msg-concurrent",
		PayloadJson: `{"event_type":"message"}`,
		NextRetryAt: now.Add(-time.Second).Unix(),
		Status:      SubRetryStatusPending,
		CreatedAt:   now.Add(-time.Minute).Unix(),
		UpdatedAt:   now.Add(-time.Minute).Unix(),
	})

	var mu sync.Mutex
	sent := 0
	subRetryNotifyFunc = func(url string, headers map[string]string, body string) error {
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		sent++
		mu.Unlock()
		return nil
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ProcessSubEventRetries(context.Background(), now)
		}()
	}
	wg.Wait()
	if sent != 1 {
		t.Fatalf("expected exactly 1 delivery across concurrent workers, got %d", sent)
	}
}
