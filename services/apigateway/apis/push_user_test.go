package apis

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestPushToUsersRejectsInvalidRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tooManyTargets := make([]string, maxPushToUsersTargets+1)
	for i := range tooManyTargets {
		tooManyTargets[i] = fmt.Sprintf("u%d", i)
	}
	tooManyBody, _ := json.Marshal(map[string]any{
		"target_ids": tooManyTargets,
		"push_data":  map[string]any{"push_title": "朋友圈", "push_text": "新动态"},
	})
	cases := []struct {
		name string
		body string
	}{
		{name: "empty body", body: `{}`},
		{name: "missing push text", body: `{"target_ids":["u1"],"push_data":{"push_title":"朋友圈","push_text":"   "}}`},
		{name: "empty target ids", body: `{"target_ids":[],"push_data":{"push_title":"朋友圈","push_text":"有新评论"}}`},
		{name: "exceeds max targets", body: string(tooManyBody)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/apigateway/push/user", bytes.NewBufferString(tc.body))
			c.Request.Header.Set("Content-Type", "application/json")
			PushToUsers(c)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("expected HTTP 400 for %s, got %d (%s)", tc.name, w.Code, w.Body.String())
			}
		})
	}
}
