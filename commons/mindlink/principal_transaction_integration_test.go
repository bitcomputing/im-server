//go:build integration

package mindlink

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func principalProof(t *testing.T) (*Verifier, *Authorization, *DisableAuthoritySource) {
	t.Helper()
	return ownerPrincipalProof(t, "42", "new-avatar", "3")
}

func ownerPrincipalProof(t *testing.T, owner, avatar, digit string) (*Verifier, *Authorization, *DisableAuthoritySource) {
	t.Helper()
	trust, key := fixtureTrust()
	trust.MutationOperations = []string{OperationPrincipalEnsure}
	v, err := NewVerifier([]Trust{trust})
	if err != nil {
		t.Fatal(err)
	}
	claims := fixtureClaims("")
	claims["operation_type"], claims["path"], claims["actor_kind"], claims["actor_id"] = OperationPrincipalEnsure, PrincipalEnsurePath, "system", trust.SystemActorID
	claims["request_id"], claims["expected_policy_version"], claims["desired_policy_version"] = strings.Repeat("e", 64), int64(0), int64(1)
	claims["target_id"] = "ma" + strings.Repeat(digit, 30)
	claims["owner_id"], claims["operation_id"], claims["jti"] = owner, strings.Repeat(digit, 64), strings.Repeat(digit, 64)
	claims["iat"], claims["exp"] = time.Now().Unix(), time.Now().Unix()+60
	var c Claims
	if DecodeStrictObject(fixtureJSON(t, claims), &c, claimFields) != nil {
		t.Fatal("fixture claims")
	}
	b := PrincipalEnsureRequest{OperationID: c.OperationID, RequestID: c.RequestID, PrincipalID: c.TargetID, AvatarID: avatar, TargetAvatarGeneration: 1, DesiredPolicyVersion: 1, DisplayName: strings.Repeat("😀", 80)}
	b.RequestDigest, err = PrincipalEnsureDigest(c, &b)
	if err != nil {
		t.Fatal(err)
	}
	raw := fixtureJSON(t, b)
	claims["request_digest"], claims["body_sha256"] = b.RequestDigest, fmt.Sprintf("%x", sha256.Sum256(raw))
	token := fixtureToken(t, key, []byte(`{"alg":"EdDSA","typ":"mindlink-actor+jwt","kid":"fixture-key"}`), fixtureJSON(t, claims))
	auth, err := v.Verify(fixtureRequest(t, token, "POST", PrincipalEnsurePath, string(raw)), OperationPrincipalEnsure, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := authoritySnapshot(auth)
	snapshot["version"], snapshot["operation_type"], snapshot["lifecycle_state"], snapshot["retired_at_unix_seconds"] = "mindlink-principal-authority-v1", OperationPrincipalEnsure, "active", int64(0)
	snapshot["avatar_id"], snapshot["target_avatar_generation"], snapshot["expected_policy_version"], snapshot["desired_policy_version"], snapshot["display_name"] = b.AvatarID, int64(1), int64(0), int64(1), b.DisplayName
	source, _ := sourceChild(t, string(fixtureJSON(t, snapshot)), 0, 0)
	if err := os.WriteFile(source.configPath, fixtureJSON(t, map[string]any{"Output": string(fixtureJSON(t, snapshot)), "Principal": true}), 0600); err != nil {
		t.Fatal(err)
	}
	return v, auth, source
}

func TestMySQLPrincipalEnsureAtomicNativeReceiptAndReplay(t *testing.T) {
	db := nativeFixture(t)
	if _, err := db.Exec("DELETE FROM mindlink_operations; DELETE FROM mindlink_owner_barriers"); err != nil {
		t.Fatal(err)
	}
	v, auth, source := principalProof(t)
	first, err := v.transactPrincipalEnsure(context.Background(), db, auth, source)
	if err != nil {
		t.Fatal(err)
	}
	if first.Replayed || v.validatePrincipalResult(first.Result, auth.claims) != nil {
		t.Fatal("invalid first receipt")
	}
	var name, state string
	var generation, policy int64
	if err := db.QueryRow(`SELECT u.nickname,p.state,p.avatar_generation,p.policy_version FROM users u JOIN mindlink_principals p ON u.app_key=p.appkey AND u.user_id=p.principal_id WHERE p.appkey=? AND p.principal_id=?`, auth.claims.AppKey, auth.claims.TargetID).Scan(&name, &state, &generation, &policy); err != nil || name != strings.Repeat("😀", 80) || state != "active" || generation != 1 || policy != 1 {
		t.Fatalf("native mismatch: %v", err)
	}
	again, err := v.transactPrincipalEnsure(context.Background(), db, auth, source)
	if err != nil || !again.Replayed || !bytes.Equal(first.Result, again.Result) {
		t.Fatalf("replay changed original: %v", err)
	}
}

func TestMySQLPrincipalEnsureCollisionRollsBackAndCannotReopenBarrier(t *testing.T) {
	for _, barrier := range []bool{false, true} {
		t.Run(fmt.Sprint(barrier), func(t *testing.T) {
			db := nativeFixture(t)
			if _, err := db.Exec("DELETE FROM mindlink_operations; DELETE FROM mindlink_owner_barriers"); err != nil {
				t.Fatal(err)
			}
			v, auth, source := principalProof(t)
			if barrier {
				if _, err := db.Exec(`INSERT INTO mindlink_owner_barriers(environment,tenant_id,appkey,owner_id,read_enabled,write_enabled) VALUES('dev','fixture-tenant','fixture-app','42',FALSE,FALSE)`); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := db.Exec(`INSERT INTO users(app_key,user_id,nickname) VALUES(?,?,'untouched')`, auth.claims.AppKey, auth.claims.TargetID); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := v.transactPrincipalEnsure(context.Background(), db, auth, source); err == nil {
				t.Fatal("collision/revocation accepted")
			}
			var n int
			if err := db.QueryRow("SELECT COUNT(*) FROM mindlink_operations").Scan(&n); err != nil || n != 0 {
				t.Fatal("left operation")
			}
			if err := db.QueryRow("SELECT COUNT(*) FROM mindlink_principals WHERE principal_id=?", auth.claims.TargetID).Scan(&n); err != nil || n != 0 {
				t.Fatal("left projection")
			}
			if barrier {
				var read, write bool
				if err := db.QueryRow("SELECT read_enabled,write_enabled FROM mindlink_owner_barriers").Scan(&read, &write); err != nil || read || write {
					t.Fatal("reopened barrier")
				}
			} else {
				var name string
				if err := db.QueryRow("SELECT nickname FROM users WHERE app_key=? AND user_id=?", auth.claims.AppKey, auth.claims.TargetID).Scan(&name); err != nil || name != "untouched" {
					t.Fatal("changed colliding native user")
				}
				if err := db.QueryRow("SELECT COUNT(*) FROM mindlink_owner_barriers").Scan(&n); err != nil || n != 0 {
					t.Fatal("left owner grant")
				}
			}
		})
	}
}

func TestMySQLPrincipalEnsureInsufficientNameCapacityHasNoEffect(t *testing.T) {
	db := nativeFixture(t)
	if _, err := db.Exec("DELETE FROM mindlink_operations; ALTER TABLE users MODIFY COLUMN nickname varchar(50) DEFAULT NULL"); err != nil {
		t.Fatal(err)
	}
	v, auth, source := principalProof(t)
	if _, err := v.transactPrincipalEnsure(context.Background(), db, auth, source); err != ErrNotReady {
		t.Fatalf("capacity error: %v", err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM mindlink_operations").Scan(&count); err != nil || count != 0 {
		t.Fatal("operation created before capacity gate")
	}
}

func TestMySQLAvatarSharedAcrossOwners(t *testing.T) {
	db, _, _, _ := prepareDisableTransaction(t)
	ctx := context.Background()
	v, auth, source := ownerPrincipalProof(t, "43", "avatar-A", "3")
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := assertPrincipalProjectionAbsent(ctx, tx, auth.claims, "avatar-A"); err != nil {
		t.Fatal("other owner's projection blocked absent retirement", err)
	}
	wrong := auth.claims
	wrong.OwnerID = "42"
	if err := assertPrincipalProjectionAbsent(ctx, tx, wrong, "avatar-A"); err != ErrNotReady {
		t.Fatal("same owner's existing avatar was ignored", err)
	}
	wrong = auth.claims
	wrong.TargetID = disablePrincipal
	if err := assertPrincipalProjectionAbsent(ctx, tx, wrong, "avatar-A"); err != ErrNotReady {
		t.Fatal("existing native principal was ignored", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	first, err := v.transactPrincipalEnsure(ctx, db, auth, source)
	if err != nil {
		t.Fatal("second owner", err)
	}
	if _, err := db.Exec(`INSERT INTO mindlink_conversations(environment,tenant_id,appkey,owner_id,conversation_id,kind,channel_type,native_target_id,owner_im_id,policy_version,state,members_json)
 SELECT environment,tenant_id,appkey,owner_id,SHA2(principal_id,256),'owner_avatar_dm',1,principal_id,owner_id,1,'active','[]'
 FROM mindlink_principals WHERE avatar_id='avatar-A'`); err != nil {
		t.Fatal(err)
	}
	fence, err := NewNativeFence(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range []struct {
		owner, target string
		want          error
	}{
		{"42", disablePrincipal, nil}, {"43", auth.claims.TargetID, nil},
		{"42", auth.claims.TargetID, ErrForbidden}, {"43", disablePrincipal, ErrForbidden},
	} {
		if err := fence.AuthorizeOwnerPrincipal(ctx, auth.claims.AppKey, pair.owner, pair.target); err != pair.want {
			t.Fatal(pair, err)
		}
	}
	disable, original := authorityProof(t, time.Now(), "system", false)
	retirement, _ := sourceChild(t, string(fixtureJSON(t, authoritySnapshot(original))), 0, 0)
	if err := retirement.Check(ctx, disable, original); err != nil {
		t.Fatal(err)
	}
	if _, err := disable.transactPrincipalDisable(ctx, db, original); err != nil {
		t.Fatal("retire first owner", err)
	}
	again, err := v.transactPrincipalEnsure(ctx, db, auth, source)
	if err != nil || !again.Replayed || !bytes.Equal(first.Result, again.Result) {
		t.Fatal("second owner lost receipt", err)
	}
	var states string
	if err := db.QueryRow(`SELECT GROUP_CONCAT(CONCAT(p.owner_id,':',p.state,':',l.state) ORDER BY p.owner_id)
 FROM mindlink_principals p JOIN mindlink_principal_lifecycle l USING(environment,tenant_id,appkey,owner_id,principal_id,avatar_id)
 WHERE p.avatar_id='avatar-A'`).Scan(&states); err != nil || states != "42:disabled:retired,43:active:open" {
		t.Fatal(states, err)
	}
}

func TestMySQLAvatarOwnerUpgradeRestoresOriginalRequest(t *testing.T) {
	db, _, _, _ := prepareDisableTransaction(t)
	ctx := context.Background()
	cfg := ownedDBConfig(t)
	if err := db.QueryRow("SELECT DATABASE()").Scan(&cfg.DBName); err != nil || !strings.HasPrefix(cfg.DBName, "mindlink_policy_c82_native_") {
		t.Fatal("unowned database")
	}
	if _, err := db.Exec(`ALTER TABLE mindlink_principals DROP INDEX uniq_mindlink_avatar, ADD UNIQUE KEY uniq_mindlink_avatar(environment,tenant_id,appkey,avatar_id);
 ALTER TABLE mindlink_principal_lifecycle DROP INDEX uniq_mindlink_lifecycle_avatar, ADD UNIQUE KEY uniq_mindlink_lifecycle_avatar(environment,tenant_id,appkey,avatar_id);
 UPDATE globalconfs SET conf_value='20261125' WHERE conf_key='jimdb_version'`); err != nil {
		t.Fatal(err)
	}
	v, a, src := ownerPrincipalProof(t, "42", "shared", "4")
	first, err := v.transactPrincipalEnsure(ctx, db, a, src)
	if err != nil {
		t.Fatal(err)
	}
	other, b, srcB := ownerPrincipalProof(t, "43", "shared", "5")
	if _, err := other.transactPrincipalEnsure(ctx, db, b, srcB); err != ErrUnknownResult {
		t.Fatal("legacy collision", err)
	}
	// MySQL commits DDL per statement. Simulate interruption between the two indexes.
	migration, err := os.ReadFile("../dbcommons/sqls/20261218.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(strings.SplitN(string(migration), ";", 2)[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := NewNativeFence(ctx, db); err != ErrNotReady {
		t.Fatal("partial upgrade ready", err)
	}
	if err := upgradeNativeFixture(t, db, cfg, expectedSchemaVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := NewNativeFence(ctx, db); err != nil {
		t.Fatal(err)
	}
	if result, err := other.transactPrincipalEnsure(ctx, db, b, srcB); err != nil || result.Replayed {
		t.Fatal("original operation did not recover", err)
	}
	if result, err := v.transactPrincipalEnsure(ctx, db, a, src); err != nil || !result.Replayed || !bytes.Equal(result.Result, first.Result) {
		t.Fatal("old receipt changed", err)
	}
	dup, alias, source := ownerPrincipalProof(t, "43", "shared", "6")
	if _, err := dup.transactPrincipalEnsure(ctx, db, alias, source); err == nil {
		t.Fatal("second principal for the same owner and avatar")
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM mindlink_operations").Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
}
