package internal

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOutgoingPermissionFailureDoesNotBlockIndependentMessages(t *testing.T) {
	ctx := context.Background()
	serverDB := newTestDB(t)
	server := testCoordinator(t, serverDB, "secret")
	client := newTestDB(t)
	mustConnect(t, client, "work", server.URL, "secret", "#dev", "#ops")
	remote, err := getRemote(client, "work")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := localCredential(client, remote.ServerID, "")
	if err != nil {
		t.Fatal(err)
	}
	remote.Token = owner.Secret
	// This agent previously connected to both rooms, then its owner removed
	// it from one: a restriction row of its own, not its owner's access.
	key, err := localCredential(client, remote.ServerID, "blocked")
	if err != nil {
		t.Fatal(err)
	}
	var agent Principal
	if err = remoteRequest(ctx, *remote, "POST", "/v1/agents", registrationRequest{Credential: key.Secret, Name: "blocked", Channels: []string{"#dev", "#ops"}}, &agent); err != nil {
		t.Fatal(err)
	}
	if _, err = client.Exec("UPDATE local_credentials SET principal_id=?,status='active' WHERE server_id=? AND agent_name='blocked'", agent.ID, remote.ServerID); err != nil {
		t.Fatal(err)
	}
	if _, err = serverDB.Exec("UPDATE permissions SET can_read=0,can_write=0 WHERE principal_id=? AND channel='#dev'", agent.ID); err != nil {
		t.Fatal(err)
	}
	queue := func(sender, target, body string) *Message {
		t.Helper()
		m, err := Send(client, sender, target, body, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	root := queue("blocked", "#work/dev", "blocked root")
	queue("blocked", root.ID, "blocked reply")
	waiting := queue("allowed", root.ID, "wait for parent")
	independent := queue("allowed", "#work/dev", "independent root")
	reply := queue("allowed", independent.ID, "independent reply")
	queue("blocked", "#work/ops", "same agent, permitted room")
	var attempts atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages" {
			attempts.Add(1)
		}
		server.Config.Handler.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	remote.URL = proxy.URL
	if _, err = client.Exec("UPDATE remotes SET url=? WHERE name='work'", proxy.URL); err != nil {
		t.Fatal(err)
	}
	stats, err := syncRemote(ctx, client, *remote)
	firstFailure := err
	pushed := stats.Pushed
	if pushed != 3 || err == nil || !strings.Contains(err.Error(), "#dev as blocked") || !strings.Contains(err.Error(), "1 replies waiting for queued parent "+root.ID) {
		t.Fatalf("independent delivery or diagnostic: pushed=%d err=%v", pushed, err)
	}
	if got := attempts.Load(); got != 4 {
		t.Fatalf("expected one denied attempt and three deliveries, got %d requests", got)
	}
	var count int
	if err = serverDB.QueryRow("SELECT COUNT(*) FROM messages WHERE id IN (?,?)", root.ID, waiting.ID).Scan(&count); err != nil || count != 0 {
		t.Fatal("denied root or dependent reply reached server", count, err)
	}
	stored, err := findMessageByID(serverDB, reply.ID)
	if err != nil || stored.ParentID == nil || *stored.ParentID != independent.ID {
		t.Fatal("independent thread changed", stored, err)
	}
	if pending, err := PendingRemoteCount(client, "work"); err != nil || pending != 3 {
		t.Fatal("failed messages were lost or acknowledged", pending, err)
	}
	root.Pending, waiting.Pending = true, true
	if refusal := SendRefusal(client, root); !strings.Contains(refusal, "NOT DELIVERED: blocked (profile "+agent.ID+") may not write to #dev") || !strings.Contains(refusal, "grpvn grant "+agent.ID+" --channel '#dev' --write") {
		t.Fatal("send output does not explain the refusal", refusal)
	}
	if refusal := SendRefusal(client, waiting); refusal != "" {
		t.Fatal("a permitted sender was reported as refused", refusal)
	}
	if line := RefusedSendsLine(client, "blocked"); !strings.Contains(line, "2 to #dev on "+proxy.URL+" (HTTP 403)") || strings.Contains(line, "#ops") {
		t.Fatal("prompt notice does not name the refused route", line)
	}
	if line := RefusedSendsLine(client, "allowed"); line != "" {
		t.Fatal("prompt notice blamed a permitted sender", line)
	}
	if status := pendingDelivery(client, root.ID, "blocked"); status["label"] != "Channel access required" {
		t.Fatal("UI hides the actual refusal", status)
	}
	if status := pendingDelivery(client, waiting.ID, "allowed"); status["label"] != "Waiting for earlier message" {
		t.Fatal("UI hides the queued parent", status)
	}
	lease, claimed, claimErr := claimSync(client, *remote, true, time.Now())
	if claimErr != nil || !claimed {
		t.Fatal("sync lease", claimed, claimErr)
	}
	if err = finishSync(client, *remote, lease, time.Second, stats, firstFailure); err != nil {
		t.Fatal(err)
	}
	var retry int64
	if err = client.QueryRow("SELECT retry_at FROM sync_schedule WHERE remote_name='work'").Scan(&retry); err != nil || retry != 0 {
		t.Fatal("one refused agent put the whole source into cooldown", retry, err)
	}
	queue("allowed", "#work/dev", "new healthy send during refusal cooldown")
	stats, err = SyncDue(ctx, client, "work", time.Second)
	if err == nil || stats.Pushed != 1 || attempts.Load() != 5 {
		t.Fatal("refusal was retried too soon or healthy send was delayed", stats, attempts.Load(), err)
	}
	// The transport must not enroll a removed agent to repair delivery.
	p, _ := findPrincipal(serverDB, "id=?", agent.ID)
	if principalPermission(serverDB, p, "#dev", true) {
		t.Fatal("sync silently restored a removed channel grant")
	}
	// Once explicitly granted again, retry the same IDs in parent-first order.
	if _, err = serverDB.Exec("UPDATE permissions SET can_read=1,can_write=1 WHERE principal_id=? AND channel='#dev'", agent.ID); err != nil {
		t.Fatal(err)
	}
	remote.retrySends = true
	if pushed, err = pushOutgoing(ctx, client, *remote); err != nil || pushed != 3 {
		t.Fatal("retry failed", pushed, err)
	}
	if pushed, err = pushOutgoing(ctx, client, *remote); err != nil || pushed != 0 {
		t.Fatal("retry duplicated acknowledged messages", pushed, err)
	}
	if status := pendingDelivery(client, root.ID, "blocked"); status != nil {
		t.Fatal("delivered message retained a failure label", status)
	}
	if err = serverDB.QueryRow("SELECT COUNT(*) FROM messages").Scan(&count); err != nil || count != 7 {
		t.Fatal("delivery duplicated or dropped a message", count, err)
	}
}

func TestOutgoingJoinedFailuresPreserveCoordinatorCooldown(t *testing.T) {
	db := newTestDB(t)
	serverID := NewMessage("", "", nil).ID
	if _, err := db.Exec("INSERT INTO remotes(name,url,server_id) VALUES('work','https://example.test',?)", serverID); err != nil {
		t.Fatal(err)
	}
	remote, _ := getRemote(db, "work")
	owner, claimed, err := claimSync(db, *remote, true, time.Now())
	if err != nil || !claimed {
		t.Fatal("sync lease", claimed, err)
	}
	deadline := time.Now().Add(10 * time.Minute)
	failure := errors.Join(
		&remoteHTTPError{Status: 403, Message: "#dev as blocked: channel permission required"},
		&remoteHTTPError{Status: 429, Message: "try later", RetryAt: deadline},
	)
	if err = finishSync(db, *remote, owner, time.Second, SyncStats{Pushed: 1}, failure); err != nil {
		t.Fatal(err)
	}
	var retry int64
	if err = db.QueryRow("SELECT retry_at FROM sync_schedule WHERE remote_name='work'").Scan(&retry); err != nil || retry < deadline.UnixMilli() {
		t.Fatal("permission failure hid coordinator cooldown", retry, err)
	}
}

func TestOutgoingSourceFailuresStopThePass(t *testing.T) {
	for _, status := range []int{http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			serverDB := newTestDB(t)
			server := testCoordinator(t, serverDB, "secret")
			client := newTestDB(t)
			mustConnect(t, client, "work", server.URL, "secret", "#dev")
			remote, _ := getRemote(client, "work")
			owner, _ := localCredential(client, remote.ServerID, "")
			remote.Token = owner.Secret
			if _, err := agentRemote(context.Background(), client, *remote, "alice", "#dev"); err != nil {
				t.Fatal(err)
			}
			for _, body := range []string{"first", "second"} {
				if _, err := Send(client, "alice", "#work/dev", body, "", false); err != nil {
					t.Fatal(err)
				}
			}
			var attempts atomic.Int64
			failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				w.Header().Set("Retry-After", "60")
				apiError(w, status, "try later")
			}))
			defer failed.Close()
			remote.URL = failed.URL
			pushed, err := pushOutgoing(context.Background(), client, *remote)
			var failure *remoteHTTPError
			if pushed != 0 || !errors.As(err, &failure) || failure.Status != status || failure.RetryAt.IsZero() || attempts.Load() != 1 {
				t.Fatal("source failure or cooldown was ignored", pushed, attempts.Load(), err)
			}
			if pending, err := PendingRemoteCount(client, "work"); err != nil || pending != 2 {
				t.Fatal("source failure discarded queued sends", pending, err)
			}
		})
	}
}
