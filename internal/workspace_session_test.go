package internal

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func savedDesktopSession(t *testing.T, endpoint string) (*sql.DB, *Principal, Remote) {
	t.Helper()
	db := newTestDB(t)
	seedTestAgent(t, db, "local-token", "person", []string{"*", "@*"})
	_, _ = db.Exec("UPDATE principals SET kind='human' WHERE name='person'")
	person, _ := participantByAddress(db, "person")
	server := NewMessage("", "", nil).ID
	for _, item := range []struct {
		q string
		a []any
	}{
		{"INSERT INTO remotes(name,url,server_id,token) VALUES('work',?,?,'old-access')", []any{endpoint, server}},
		{"INSERT INTO local_credentials(server_id,agent_name,credential,principal_id,status) VALUES(?,'','old-access','remote-person','active')", []any{server}},
		{"INSERT INTO remote_human_sessions(server_id,local_principal_id,principal_id,name,client_id,refresh_token,expires_at) VALUES(?,?,'remote-person','person','desktop','old-refresh',0)", []any{server, person.ID}},
		// Offline access retains previously confirmed remote membership; local
		// administrator rights are not a substitute for that saved permission.
		{"INSERT INTO remote_channel_details(remote_name,channel,can_read,can_write,is_open,can_manage) VALUES('work','#private',1,1,0,0)", nil},
	} {
		if _, err := db.Exec(item.q, item.a...); err != nil {
			t.Fatal(err)
		}
	}
	return db, person, Remote{DB: db, Name: "work", URL: endpoint, ServerID: server, Token: "old-access"}
}

func TestDesktopConcurrentRefreshUsesOneRotatingToken(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeJSON(w, 200, humanTokens{Access: "fresh-access", Refresh: "fresh-refresh", Expires: 3600})
	}))
	defer server.Close()
	db, _, remote := savedDesktopSession(t, server.URL)
	var wg sync.WaitGroup
	failures := make(chan error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			copy := remote
			err := refreshHumanRemote(context.Background(), db, &copy)
			if err == nil && copy.Token != "fresh-access" {
				err = errors.New("request retained stale access token")
			}
			failures <- err
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("concurrent requests consumed refresh token more than once", calls.Load())
	}
	// A request prepared before another process refreshed must reload its token.
	if err := refreshHumanRemote(context.Background(), db, &remote); err != nil || remote.Token != "fresh-access" {
		t.Fatal("stale caller did not adopt refreshed credential", err)
	}
}

func TestDesktopTemporaryRefreshFailurePreservesSignIn(t *testing.T) {
	for _, kind := range []string{"timeout", "gateway", "rate-limit", "truncated"} {
		t.Run(kind, func(t *testing.T) {
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch kind {
				case "timeout":
					select {
					case <-r.Context().Done():
					case <-release:
					}
				case "gateway":
					writeJSON(w, 503, map[string]string{"error": "invalid_grant"})
				case "rate-limit":
					writeJSON(w, 429, map[string]string{"error": "invalid_grant"})
				case "truncated":
					w.Write([]byte(`{"access_token":`))
				}
			}))
			defer func() { close(release); server.Close() }()
			db, person, remote := savedDesktopSession(t, server.URL)
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			err := refreshHumanRemote(ctx, db, &remote)
			if err == nil || errors.Is(err, errWorkspaceSignIn) || workspaceNeedsSignIn(db, remote.ServerID) {
				t.Fatal("temporary failure required signing in", err)
			}
			var secret, refresh, profile string
			_ = db.QueryRow("SELECT credential FROM local_credentials WHERE server_id=?", remote.ServerID).Scan(&secret)
			_ = db.QueryRow("SELECT refresh_token,principal_id FROM remote_human_sessions WHERE server_id=?", remote.ServerID).Scan(&refresh, &profile)
			if secret != "old-access" || refresh != "old-refresh" || profile != "remote-person" || !(&webServer{db: db, local: true}).can(person, "#work/private", false) {
				t.Fatal("connectivity failure discarded credentials or locked cached chat")
			}
			w := httptest.NewRecorder()
			workspaceError(w, remote.Name, err)
			if w.Code != 503 || !bytes.Contains(w.Body.Bytes(), []byte("workspace_unavailable")) || bytes.Contains(w.Body.Bytes(), []byte("workspace_sign_in_required")) {
				t.Fatal("connectivity error was presented as sign-in failure", w.Code, w.Body.String())
			}
		})
	}
}

func TestDesktopReopensCachedDMWithoutNetwork(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); http.Error(w, "offline", 503) }))
	defer server.Close()
	db, person, _ := savedDesktopSession(t, server.URL)
	target, err := ensureDirectThread(db, "work", person.ID, "peer-profile", "peer", "agent")
	if err != nil {
		t.Fatal(err)
	}
	service := &webServer{db: db, local: true}
	reply := httptest.NewRecorder()
	request := httptest.NewRequest("POST", "/v1/chat/direct-conversations", bytes.NewBufferString(`{"Workspace":"work","Peer":"peer"}`))
	service.directConversations(reply, request, person)
	if reply.Code != 200 || requests.Load() != 0 {
		t.Fatal("reopening cached DM waited on the coordinator", reply.Code, requests.Load())
	}
	if target != "@work/peer" {
		t.Fatal("DM target changed", target)
	}
}

func TestDesktopExpiredSessionLocksCachedConversations(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 400, map[string]string{"error": "invalid_grant"})
	}))
	defer server.Close()
	db, person, remote := savedDesktopSession(t, server.URL)
	target, err := ensureDirectThread(db, "work", person.ID, "peer-profile", "peer", "agent")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = Send(db, "peer", "#work/private", "Cached private history", "", false)
	_, _ = Send(db, "peer", "#local", "Local history", "", false)
	if err = refreshHumanRemote(context.Background(), db, &remote); !errors.Is(err, errWorkspaceSignIn) || !workspaceNeedsSignIn(db, remote.ServerID) {
		t.Fatal("an explicit rejected credential did not require sign-in", err)
	}
	service := &webServer{db: db, local: true}
	for _, where := range []string{"#work/private", target} {
		if service.can(person, where, false) || service.can(person, where, true) {
			t.Fatal("expired workspace exposed cached conversation", where)
		}
	}
	if !service.can(person, "#local", false) {
		t.Fatal("expired remote blocked local chat")
	}
	var count int
	_ = db.QueryRow("SELECT COUNT(*) FROM messages WHERE target='#work/private'").Scan(&count)
	if count != 1 {
		t.Fatal("locking an expired session deleted its history")
	}
}

func TestDesktopSignOutWinsInFlightRefreshAndUnavailableRevocation(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			once.Do(func() { close(started) })
			<-release
			writeJSON(w, 200, humanTokens{Access: "late-access", Refresh: "late-refresh", Expires: 3600})
			return
		}
		http.Error(w, "temporarily unavailable", 503)
	}))
	defer server.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	db, person, remote := savedDesktopSession(t, server.URL)
	_, _ = Send(db, "peer", "#local", "Local chat is retained", "", false)
	done := make(chan error, 1)
	go func() { copy := remote; done <- refreshHumanRemote(context.Background(), db, &copy) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not start")
	}
	service := &webServer{db: db, local: true}
	reply := httptest.NewRecorder()
	service.signOutWorkspace(reply, httptest.NewRequest("POST", "/v1/auth/logout?workspace=work", nil), person, "work")
	if reply.Code != 200 {
		t.Fatal("offline sign-out failed", reply.Code)
	}
	close(release)
	if err := <-done; !errors.Is(err, errWorkspaceSignIn) {
		t.Fatal("in-flight refresh restored signed-out credentials", err)
	}
	var secret, refresh, id string
	_ = db.QueryRow("SELECT credential FROM local_credentials WHERE server_id=? AND agent_name=''", remote.ServerID).Scan(&secret)
	_ = db.QueryRow("SELECT refresh_token,principal_id FROM remote_human_sessions WHERE server_id=?", remote.ServerID).Scan(&refresh, &id)
	if secret != "" || refresh != "" || id != "remote-person" || workspaceSessionStatus(db, remote.ServerID) != "signed_out" {
		t.Fatal("sign-out lost profile or retained a credential")
	}
	if service.can(person, "#work/private", false) {
		t.Fatal("signed-out cache remained accessible")
	}
	var messages int
	_ = db.QueryRow("SELECT COUNT(*) FROM messages WHERE target='#local'").Scan(&messages)
	if messages != 1 {
		t.Fatal("workspace sign-out removed local chat")
	}
}
