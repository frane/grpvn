package internal

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDesktopUnknownRemoteMembershipDoesNotFallBackToLocalAdmin(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"channels": []map[string]any{{"name": "#vault", "read": false, "write": false, "manage": true, "joined": false}}})
	}))
	defer upstream.Close()
	db, person, remote := savedDesktopSession(t, upstream.URL)
	access, _ := newChannelAccess(CoordinatorOptions{LocalUI: true})
	access.db = db
	s := &webServer{db: db, local: true, access: access}
	if s.can(person, "#work/vault", false) || s.can(person, "#work/vault", true) {
		t.Fatal("missing remote membership fell back to the local administrator")
	}
	if err := discoverHumanChannels(context.Background(), db, remote, person.ID); err != nil {
		t.Fatal(err)
	}
	var read, manage bool
	if err := db.QueryRow("SELECT can_read,can_manage FROM remote_channel_details WHERE remote_name='work' AND channel='#vault'").Scan(&read, &manage); err != nil || read || !manage {
		t.Fatal("management-only metadata became chat access", read, manage, err)
	}
	if s.can(person, "#work/vault", false) {
		t.Fatal("management metadata exposed private cached history")
	}
}

func TestHumanAdministratorManagesPrivateMembershipWithoutReading(t *testing.T) {
	s, _, call := inboxFixture(t)
	id := credentialHash("human-token")[:32]
	if _, err := s.db.Exec("INSERT INTO permissions(principal_id,channel,can_read,can_write) VALUES(?,'*',1,1)", id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO principal_approvals(principal_id,approved) VALUES(?,1)", id); err != nil {
		t.Fatal(err)
	}
	seedTestAgent(t, s.db, "owner", "owner", []string{"#vault"})
	seedTestAgent(t, s.db, "peer", "peer", []string{"#general"})
	if _, err := Send(s.db, "owner", "#vault", "Private history", "", false); err != nil {
		t.Fatal(err)
	}
	admin, _ := findPrincipal(s.db, "id=?", id)
	if status, body := call("GET", "/v1/chat/messages?target=%23vault", nil); status != 403 {
		t.Fatal("administration exposed private history", status, body)
	}
	if status, body := call("GET", "/v1/chat/channels?browse=1", nil); status != 200 {
		t.Fatal(status, body)
	} else {
		for _, value := range body["channels"].([]any) {
			if value.(map[string]any)["name"] == "#vault" {
				t.Fatal("management-only metadata was sent to an older client")
			}
		}
	}
	status, body := call("GET", "/v1/chat/channels?browse=1&manage=1", nil)
	if status != 200 {
		t.Fatal(status, body)
	}
	found := false
	for _, value := range body["channels"].([]any) {
		channel := value.(map[string]any)
		if channel["name"] == "#vault" {
			found = true
			if channel["read"] != false || channel["write"] != false || channel["joined"] != false || channel["manage"] != true {
				t.Fatal("management was confused with channel access", channel)
			}
		}
	}
	if !found {
		t.Fatal("human administrator cannot discover channel management")
	}
	if _, err := InviteWorkspaceAgent(s.db, s.access, admin, "#vault", "peer", true); err != nil {
		t.Fatal(err)
	}
	if principalPermission(s.db, admin, "#vault", false) {
		t.Fatal("adding another member silently enrolled the administrator")
	}
	if status, body := call("GET", "/v1/chat/memberships?channel=%23vault", nil); status != 200 || len(body["members"].([]any)) != 2 {
		t.Fatal("human admin cannot manage actual members", status, body)
	}
	if status, body := call("POST", "/v1/chat/memberships", map[string]any{"Channel": "#vault", "Action": "join"}); status != 200 {
		t.Fatal("explicit admin join failed", status, body)
	}
	if status, body := call("GET", "/v1/chat/messages?target=%23vault", nil); status != 200 || len(body["messages"].([]any)) != 1 {
		t.Fatal("explicit join did not unlock history", status, body)
	}
	if status, body := call("POST", "/v1/chat/memberships", map[string]any{"Channel": "#vault", "Action": "leave"}); status != 200 {
		t.Fatal(status, body)
	}
	if status, body := call("GET", "/v1/chat/messages?target=%23vault", nil); status != 403 {
		t.Fatal("leaving retained private history access", status, body)
	}
	admin.scopes = map[string]bool{"grpvn.read": true}
	if humanChannelAdministrator(s.db, s.access, admin, "#vault") {
		t.Fatal("read-only credential obtained membership management")
	}
}

func TestWorkspaceRoleDoesNotJoinPrivateChannelsAndMembersCanBeRemoved(t *testing.T) {
	s, _, call := inboxFixture(t)
	seedTestAgent(t, s.db, "human-token", "frane", []string{"*"})
	if _, err := s.db.Exec("INSERT INTO principal_approvals(principal_id,approved) VALUES(?,1) ON CONFLICT(principal_id) DO UPDATE SET approved=1", credentialHash("human-token")[:32]); err != nil {
		t.Fatal(err)
	}
	seedTestAgent(t, s.db, "other-admin", "other-agent", []string{"*"})
	other, err := findPrincipal(s.db, "id=?", credentialHash("other-admin")[:32])
	if err != nil {
		t.Fatal(err)
	}
	code, body := call("POST", "/v1/chat/channels", map[string]any{"Channel": "#private"})
	if code != 201 {
		t.Fatal(code, body)
	}
	if principalPermission(s.db, other, "#private", false) {
		t.Fatal("workspace role enrolled an unrelated agent")
	}
	_ = cachePrincipal(s.db, other)
	if principalPermission(s.db, other, "#private", false) {
		t.Fatal("cached role bypassed private membership")
	}
	owner, err := findPrincipal(s.db, "id=?", credentialHash("human-token")[:32])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InviteWorkspaceAgent(s.db, s.access, owner, "#private", "other-agent", true); err != nil {
		t.Fatal(err)
	}
	other, _ = findPrincipal(s.db, "id=?", other.ID)
	if !principalPermission(s.db, other, "#private", true) {
		t.Fatal("explicit invite did not join")
	}
	code, body = call("GET", "/v1/chat/memberships?channel=%23private", nil)
	if code != 200 || len(body["members"].([]any)) != 2 {
		t.Fatal(code, body)
	}
	code, body = call("DELETE", "/v1/chat/memberships", map[string]any{"Channel": "#private", "MemberID": other.ID})
	if code != 200 {
		t.Fatal(code, body)
	}
	other, _ = findPrincipal(s.db, "id=?", other.ID)
	if principalPermission(s.db, other, "#private", false) || principalPermission(s.db, other, "#private", true) {
		t.Fatal("removed administrator retained private channel access")
	}
	if !principalPermission(s.db, other, "*", true) {
		t.Fatal("channel removal revoked workspace role")
	}
	if ensureSendChannel(s.db, s.access, other, "#private") {
		t.Fatal("removed agent silently rejoined private channel")
	}
}

func TestWorkspaceAdministrationCannotGrantAnUnjoinedPrivateChannel(t *testing.T) {
	s, handler, call := inboxFixture(t)
	seedTestAgent(t, s.db, "human-token", "frane", []string{"*"})
	_, _ = s.db.Exec("INSERT INTO principal_approvals(principal_id,approved) VALUES(?,1)", credentialHash("human-token")[:32])
	if code, body := call("POST", "/v1/chat/channels", map[string]any{"Channel": "#private"}); code != 201 {
		t.Fatal(code, body)
	}
	seedTestAgent(t, s.db, "outsider-admin", "outsider", []string{"*"})
	seedTestAgent(t, s.db, "peer", "peer", []string{"#private"})
	peer := credentialHash("peer")[:32]
	server := httptest.NewServer(handler)
	defer server.Close()
	if code, body := call("PATCH", "/v1/members/"+peer, map[string]any{"Admin": true}); code != 200 {
		t.Fatal(code, body)
	}
	member, _ := findPrincipal(s.db, "id=?", peer)
	if !principalPermission(s.db, member, "#private", true) {
		t.Fatal("role-only update erased a private membership the caller can manage")
	}
	for _, attempt := range []struct {
		method, path string
		body         any
	}{
		{"PATCH", "/v1/members/" + peer, map[string]any{"Channels": []string{"#private"}, "Write": false}},
		{"POST", "/v1/access-approvals", map[string]any{"Code": "ANYCODE", "Channels": []string{"#private"}}},
		{"DELETE", "/v1/chat/memberships", map[string]any{"Channel": "#private", "MemberID": peer}},
	} {
		if status, raw := accessRequest(t, server, attempt.method, attempt.path, "outsider-admin", attempt.body); status != 403 {
			t.Fatal(attempt.method, attempt.path, status, raw)
		}
	}
	// A workspace-role change must not erase hidden private memberships.
	if status, raw := accessRequest(t, server, "PATCH", "/v1/members/"+peer, "outsider-admin", map[string]any{"Admin": true}); status != 200 {
		t.Fatal(status, raw)
	}
	p, _ := findPrincipal(s.db, "id=?", peer)
	if !principalPermission(s.db, p, "#private", true) {
		t.Fatal("workspace-role edit erased an uneditable private grant")
	}
	if status, raw := accessRequest(t, server, "GET", "/v1/members", "outsider-admin", nil); status != 200 || strings.Contains(raw, "#private") {
		t.Fatal("private channel names leaked through workspace administration", status, raw)
	}
	if status, raw := accessRequest(t, server, "POST", "/v1/chat/memberships", "peer", map[string]any{"Channel": "#private", "Action": "leave"}); status != 200 {
		t.Fatal(status, raw)
	}
	p, _ = findPrincipal(s.db, "id=?", peer)
	if principalPermission(s.db, p, "#private", false) {
		t.Fatal("leaving retained private access")
	}
}

func TestPrivateMembershipMigrationPreservesAuthorsOnlyAndRunsOnce(t *testing.T) {
	db := newTestDB(t)
	seedTestAgent(t, db, "author", "active-agent", []string{"*"})
	seedTestAgent(t, db, "unrelated", "unrelated-agent", []string{"*"})
	seedTestAgent(t, db, "old-owner", "owner", []string{"*", "#project"})
	seedTestAgent(t, db, "copied-child", "copied-agent", []string{"*", "#project"})
	if _, err := db.Exec("UPDATE principals SET parent_id=? WHERE id=?", credentialHash("old-owner")[:32], credentialHash("copied-child")[:32]); err != nil {
		t.Fatal(err)
	}
	author := credentialHash("author")[:32]
	unrelated := credentialHash("unrelated")[:32]
	m, err := Send(db, "active-agent", "#project", "Existing collaboration", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO message_principals(message_id,principal_id) VALUES(?,?)", m.ID, author); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("DELETE FROM schema_version WHERE version>=4"); err != nil {
		t.Fatal(err)
	}
	if err = Migrate(db); err != nil {
		t.Fatal(err)
	}
	p, _ := findPrincipal(db, "id=?", author)
	q, _ := findPrincipal(db, "id=?", unrelated)
	if !principalPermission(db, p, "#project", true) || principalPermission(db, q, "#project", false) {
		t.Fatal("migration mixed participation with workspace role")
	}
	// The unused copy is gone. The agent still reaches #project through its
	// owner, but that alone neither lists it as a member nor enrolls it.
	child, _ := findPrincipal(db, "id=?", credentialHash("copied-child")[:32])
	var copied bool
	if err = db.QueryRow("SELECT EXISTS(SELECT 1 FROM permissions WHERE principal_id=? AND channel='#project')", child.ID).Scan(&copied); err != nil || copied {
		t.Fatal("unused copied owner grant survived the migration", err)
	}
	if !inheritedOnly(db, child, "#project") || memberJoined(db, child, "#project") {
		t.Fatal("inherited access enrolled the agent as a member")
	}
	if _, err = db.Exec("DELETE FROM permissions WHERE principal_id=? AND channel='#project'", author); err != nil {
		t.Fatal(err)
	}
	if err = Migrate(db); err != nil {
		t.Fatal(err)
	}
	p, _ = findPrincipal(db, "id=?", author)
	if principalPermission(db, p, "#project", false) {
		t.Fatal("historical posts undid a channel removal")
	}
}

func TestPublicWorkspaceChannelsAndAutomaticGeneralMembership(t *testing.T) {
	s, _, call := inboxFixture(t)
	owner := credentialHash("human-token")[:32]
	seedTestAgent(t, s.db, "human-token", "frane", []string{"*"})
	if _, err := s.db.Exec("INSERT INTO principal_approvals(principal_id,approved) VALUES(?,1) ON CONFLICT(principal_id) DO UPDATE SET approved=1", owner); err != nil {
		t.Fatal(err)
	}
	seedTestAgent(t, s.db, "new-member", "new-member", nil)
	peerID := credentialHash("new-member")[:32]
	if _, err := s.db.Exec("UPDATE principals SET status='pending',approval_code='JOINTEST' WHERE id=?", peerID); err != nil {
		t.Fatal(err)
	}
	if err := ApproveMember(s.db, "JOINTEST", "", []string{"@*"}, true); err != nil {
		t.Fatal(err)
	}
	peer, _ := findPrincipal(s.db, "id=?", peerID)
	if !principalPermission(s.db, peer, "#general", true) || !channelJoined(s.db, peer.ID, "#general") || !s.access.isPublic("#general") || s.access.isOpen("#general") {
		t.Fatal("general is not an automatic workspace public channel")
	}
	code, body := call("POST", "/v1/chat/channels", map[string]any{"Channel": "#lobby", "Open": true})
	if code != 201 {
		t.Fatal(code, body)
	}
	if !rpcAllowed(s.db, s.access, peer, "#lobby", false) || principalPermission(s.db, peer, "#lobby", true) {
		t.Fatal("public discovery was confused with membership")
	}
	if err := JoinWorkspaceChannel(s.db, s.access, peer, "#lobby", ""); err != nil {
		t.Fatal(err)
	}
	if !principalPermission(s.db, peer, "#lobby", true) {
		t.Fatal("workspace member could not join public channel")
	}
	code, body = call("POST", "/v1/chat/channels", map[string]any{"Channel": "#secret"})
	if code != 201 {
		t.Fatal(code, body)
	}
	if err := JoinWorkspaceChannel(s.db, s.access, peer, "#secret", ""); err == nil {
		t.Fatal("public member joined a private channel without an invitation")
	}
	if _, err := s.db.Exec("UPDATE permissions SET can_write=0 WHERE principal_id=? AND channel='#lobby'", peer.ID); err != nil {
		t.Fatal(err)
	}
	peer, _ = findPrincipal(s.db, "id=?", peer.ID)
	if err := JoinWorkspaceChannel(s.db, s.access, peer, "#lobby", ""); err != nil {
		t.Fatal(err)
	}
	if rpcAllowed(s.db, s.access, peer, "#lobby", true) || ensureSendChannel(s.db, s.access, peer, "#lobby") {
		t.Fatal("rejoining upgraded read-only access")
	}
}

func TestRegisteredAgentInheritsOwnerChannelsButNotAdministratorRole(t *testing.T) {
	db := newTestDB(t)
	access, _ := newChannelAccess(CoordinatorOptions{})
	access.db = db
	seedTestAgent(t, db, "owner", "owner", []string{"*", "#general", "#secret"})
	id := credentialHash("owner")[:32]
	if _, err := db.Exec("UPDATE principals SET kind='member' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO principal_approvals(principal_id,approved) VALUES(?,1)", id); err != nil {
		t.Fatal(err)
	}
	owner, _ := findPrincipal(db, "id=?", id)
	agent, err := registerMember(db, access, registrationRequest{Credential: "a sufficiently long unique child credential", Name: "new-agent", Channels: []string{"#general"}}, owner)
	if err != nil {
		t.Fatal(err)
	}
	if !principalPermission(db, agent, "#general", true) || !principalPermission(db, agent, "#secret", true) || principalPermission(db, agent, "*", true) {
		t.Fatal("agent did not inherit its owner's channels, or inherited workspace administration")
	}
	// Channels the owner gains later are inherited too.
	if _, err := db.Exec("INSERT INTO permissions(principal_id,channel,can_read,can_write) VALUES(?,'#later',1,1)", id); err != nil {
		t.Fatal(err)
	}
	if !principalPermission(db, agent, "#later", true) {
		t.Fatal("agent did not inherit a channel its owner joined later")
	}
	// Inherited access is not membership until the agent joins or posts.
	if memberJoined(db, agent, "#secret") {
		t.Fatal("inherited access listed the agent as a member")
	}
	// The owner narrows it: read-only, then removed. Removal must not fall
	// back to the owner's access.
	if _, err := db.Exec("INSERT INTO permissions(principal_id,channel,can_read,can_write) VALUES(?,'#secret',1,0)", agent.ID); err != nil {
		t.Fatal(err)
	}
	agent, _ = findPrincipal(db, "id=?", agent.ID)
	if !principalPermission(db, agent, "#secret", false) || principalPermission(db, agent, "#secret", true) {
		t.Fatal("read-only restriction was ignored")
	}
	if err := removeChannelGrant(db, agent, "#secret"); err != nil {
		t.Fatal(err)
	}
	if principalPermission(db, agent, "#secret", false) {
		t.Fatal("removing an agent from a channel handed it the owner's access again")
	}
	if err := cachePrincipal(db, agent); err != nil {
		t.Fatal(err)
	}
	if principalPermission(db, agent, "#secret", false) || !principalPermission(db, agent, "#later", true) {
		t.Fatal("cached permission check disagrees with the database check")
	}
	// An agent never exceeds its owner.
	if _, err := db.Exec("DELETE FROM permissions WHERE principal_id=? AND channel='#later'", id); err != nil {
		t.Fatal(err)
	}
	agent, _ = findPrincipal(db, "id=?", agent.ID)
	if principalPermission(db, agent, "#later", false) {
		t.Fatal("agent kept access its owner lost")
	}
}
