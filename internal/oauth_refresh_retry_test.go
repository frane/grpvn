package internal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDesktopRecoversDroppedRefreshResponse(t *testing.T) {
	remoteDB := newTestDB(t)
	seedTestAgent(t, remoteDB, "old-access", "person", []string{"#general"})
	person, _ := participantByAddress(remoteDB, "person")
	server := httptest.NewUnstartedServer(nil)
	base := "http://" + server.Listener.Addr().String()
	resource := base + "/mcp"
	handler, err := CoordinatorHandler(remoteDB, CoordinatorOptions{PublicURL: base})
	if err != nil {
		t.Fatal(err)
	}
	var dropped atomic.Bool
	var requests atomic.Int32
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/token" {
			handler.ServeHTTP(w, r)
			return
		}
		requests.Add(1)
		if !dropped.Swap(true) {
			// The server commits, then the connection disappears before any
			// response reaches the client. A normal retry must not log it out.
			reply := httptest.NewRecorder()
			handler.ServeHTTP(reply, r)
			if reply.Code != 200 {
				t.Errorf("initial refresh failed: %d", reply.Code)
			}
			panic(http.ErrAbortHandler)
		}
		handler.ServeHTTP(w, r)
	})
	server.Start()
	defer server.Close()
	_, err = remoteDB.Exec("INSERT INTO oauth_refresh(secret_hash,principal_id,client_id,resource,scope,expires_at) VALUES(?,?,'desktop',?,'grpvn.read grpvn.write',?)", credentialHash("old-refresh"), person.ID, resource, time.Now().Add(24*time.Hour).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	db, _, remote := savedDesktopSession(t, base)
	err = refreshHumanRemote(context.Background(), db, &remote)
	if err == nil || errors.Is(err, errWorkspaceSignIn) || workspaceNeedsSignIn(db, remote.ServerID) {
		t.Fatal("lost response discarded the session", err)
	}
	var key, originalID string
	_ = db.QueryRow("SELECT request_key FROM human_refresh_attempts WHERE server_id=?", remote.ServerID).Scan(&key)
	_ = db.QueryRow("SELECT principal_id FROM remote_human_sessions WHERE server_id=?", remote.ServerID).Scan(&originalID)
	if !validRefreshRequestKey(key) {
		t.Fatal("refresh retry identity was not saved before sending")
	}
	if !isPostgres(db) {
		var sequence int
		var name, path string
		if err = db.QueryRow("PRAGMA database_list").Scan(&sequence, &name, &path); err != nil {
			t.Fatal(err)
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
		db, err = openSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		remote.DB = db
	}
	// Simulate resuming after a long offline period: the lost response's
	// access token is already expired, but its refresh successor remains valid.
	_, err = remoteDB.Exec("UPDATE oauth_refresh_receipts SET access_expires_at=?", time.Now().Add(-time.Hour).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	if err = refreshHumanRemote(context.Background(), db, &remote); err != nil {
		t.Fatal("could not recover after reconnecting", err)
	}
	var retainedID string
	var attempts, liveTokens int
	_ = db.QueryRow("SELECT principal_id FROM remote_human_sessions WHERE server_id=?", remote.ServerID).Scan(&retainedID)
	_ = db.QueryRow("SELECT COUNT(*) FROM human_refresh_attempts").Scan(&attempts)
	_ = remoteDB.QueryRow("SELECT COUNT(*) FROM oauth_credentials WHERE credential_hash=? AND principal_id=?", credentialHash(remote.Token), person.ID).Scan(&liveTokens)
	if originalID != retainedID || attempts != 0 || liveTokens != 1 || requests.Load() != 3 || workspaceNeedsSignIn(db, remote.ServerID) {
		t.Fatal("recovery changed identity, lost credentials or repeated rotation", originalID, retainedID, attempts, liveTokens, requests.Load())
	}
}

func TestRefreshReceiptRequiresExactRetryAndHonorsRevocation(t *testing.T) {
	db := newTestDB(t)
	seedTestAgent(t, db, "access", "person", []string{"#general"})
	person, _ := participantByAddress(db, "person")
	server := httptest.NewUnstartedServer(nil)
	base := "http://" + server.Listener.Addr().String()
	handler, err := CoordinatorHandler(db, CoordinatorOptions{PublicURL: base})
	if err != nil {
		t.Fatal(err)
	}
	server.Config.Handler = handler
	server.Start()
	defer server.Close()
	_, err = db.Exec("INSERT INTO oauth_refresh(secret_hash,principal_id,client_id,resource,scope,expires_at) VALUES(?,?,'desktop',?,'grpvn.read',?)", credentialHash("original"), person.ID, base+"/mcp", time.Now().Add(time.Hour).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	key, _ := newCredential()
	request := func(key, client string) (*httptest.ResponseRecorder, humanTokens) {
		form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"original"}, "client_id": {client}, "resource": {base + "/mcp"}}
		r := httptest.NewRequest("POST", base+"/oauth/token", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		var tokens humanTokens
		_ = json.Unmarshal(w.Body.Bytes(), &tokens)
		return w, tokens
	}
	first, tokens := request(key, "desktop")
	retry, replayed := request(key, "desktop")
	if first.Code != 200 || retry.Code != 200 || tokens.Access == "" || tokens.Access != replayed.Access || tokens.Refresh != replayed.Refresh || replayed.Expires > tokens.Expires {
		t.Fatal("retry did not return the same rotation")
	}
	var sealed string
	_ = db.QueryRow("SELECT sealed_response FROM oauth_refresh_receipts").Scan(&sealed)
	if strings.Contains(sealed, tokens.Access) || strings.Contains(sealed, tokens.Refresh) {
		t.Fatal("receipt stored plaintext credentials")
	}
	other, _ := newCredential()
	for _, a := range [][2]string{{"", "desktop"}, {other, "desktop"}, {key, "other"}} {
		if reply, _ := request(a[0], a[1]); reply.Code != 400 {
			t.Fatal("spent refresh token accepted without the exact retry proof", a)
		}
	}
	form := url.Values{"token": {"original"}, "client_id": {"desktop"}}
	r := httptest.NewRequest("POST", base+"/oauth/revoke", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal("could not revoke a lost response's successor")
	}
	if reply, _ := request(key, "desktop"); reply.Code != 400 {
		t.Fatal("retry resurrected revoked credentials")
	}
	var remaining, liveAccess int
	_ = db.QueryRow("SELECT COUNT(*) FROM oauth_refresh WHERE secret_hash=?", credentialHash(tokens.Refresh)).Scan(&remaining)
	_ = db.QueryRow("SELECT COUNT(*) FROM credential_expiry WHERE credential_hash=? AND expires_at>0", credentialHash(tokens.Access)).Scan(&liveAccess)
	if remaining != 0 || liveAccess != 0 {
		t.Fatal("revocation left the recovered session usable")
	}
}
