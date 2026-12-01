//go:build integration

package mindlink

import (
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMySQLOwnerDMVisibilityUsesInboxForLegacyListAndRestore(t *testing.T) {
	db := nativeFixture(t)
	id := strings.Repeat("d", 64)
	target := "ma" + strings.Repeat("1", 30)
	if _, err := db.Exec("INSERT INTO mindlink_conversations(environment,tenant_id,appkey,owner_id,conversation_id,kind,channel_type,native_target_id,owner_im_id,policy_version,state,members_json) VALUES('dev','fixture-tenant','fixture-app','42',?,'owner_avatar_dm',1,?,'42',1,'active',?)", id, target, fixtureJSON(t, []ConversationMember{{"avatar-A", target, 2, 7}})); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations(app_key,user_id,target_id,channel_type,is_deleted) VALUES('fixture-app','42',?,1,1)", target); err != nil {
		t.Fatal(err)
	}
	trust, key := fixtureTrust()
	trust.QueryOperations = []string{OperationOwnerDMHidden}
	trust.MutationOperations = []string{OperationOwnerDMVisibility}
	v, err := NewVerifier([]Trust{trust})
	if err != nil {
		t.Fatal(err)
	}
	changes := 0
	h := NewPolicyHTTP(v, db).WithVisibilityNotifier(func(app, owner, peer string, hidden bool) {
		if app != "fixture-app" || owner != "42" || peer != target || hidden {
			t.Fatal("wrong owner notification")
		}
		changes++
	})
	call := func(method, path, op, body, targetID string, version int64) string {
		t.Helper()
		now := time.Now()
		c := Claims{Issuer: trust.Issuer, Audience: trust.Audience, Environment: trust.Environment, TenantID: trust.TenantID, AppKey: trust.AppKey, OwnerID: "42", ActorKind: "owner", ActorID: "42", TargetID: targetID, OperationType: op, Method: method, Path: path, ExpectedPolicyVersion: version, DesiredPolicyVersion: version, RequestID: "reopen", OperationID: strings.Repeat("e", 64), BodySHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(body))), IssuedAt: now.Unix(), ExpiresAt: now.Unix() + 60, JTI: strings.Repeat("f", 64)}
		c.RequestDigest = visibilityDigest(c, false)
		token := fixtureToken(t, key, []byte(`{"alg":"EdDSA","typ":"mindlink-actor+jwt","kid":"fixture-key"}`), fixtureJSON(t, c))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, fixtureRequest(t, token, method, path, body))
		if w.Code != 200 {
			t.Fatalf("%s %d %s", method, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	list := func() string { return call("GET", OwnerDMHiddenPath, OperationOwnerDMHidden, "", "42", 0) }
	if !strings.Contains(list(), id) {
		t.Fatal("legacy list lost hidden DM")
	}
	call("PUT", "/apigateway/mindlink/conversations/"+id+"/visibility", OperationOwnerDMVisibility, `{"hidden":false}`, id, 1)
	if strings.Contains(list(), id) || changes != 1 {
		t.Fatal("reopen did not restore a single DM")
	}
}
