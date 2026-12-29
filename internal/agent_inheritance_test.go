package internal

import "testing"

// An owner's agent posts with inherited access, but is not pulled into every
// @team of every owner channel until it actually joins or posts there.
func TestInheritedAgentPostsAndJoinsOnlyByParticipating(t *testing.T) {
	db := newTestDB(t)
	seedTestAgent(t, db, "owner-token", "owner", []string{"#dev"})
	seedTestAgent(t, db, "peer-token", "peer", []string{"#dev"})
	seedTestAgent(t, db, "child-token", "child", nil)
	owner, child := credentialHash("owner-token")[:32], credentialHash("child-token")[:32]
	if _, err := db.Exec("UPDATE principals SET kind='human' WHERE id=?", owner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE principals SET parent_id=? WHERE id=?", owner, child); err != nil {
		t.Fatal(err)
	}
	audience := func(body string) []string {
		t.Helper()
		m := NewMessage("peer", "#dev", []byte(body))
		if _, err := acceptRemoteMessage(db, toWire(m)); err != nil {
			t.Fatal(err)
		}
		r := loadGroupRecipients(db, m.ID)
		if r == nil {
			return nil
		}
		return *r
	}
	for _, id := range audience("@agents status?") {
		if id == child {
			t.Fatal("inherited access alone made the agent a group-mention recipient")
		}
	}
	p, _ := findPrincipal(db, "id=?", child)
	if err := cachePrincipal(db, p); err != nil {
		t.Fatal(err)
	}
	if !principalPermission(db, p, "#dev", true) {
		t.Fatal("agent did not inherit its owner's channel")
	}
	post := NewMessage("child", "#dev", []byte("on it"))
	if _, err := acceptAttributedMessage(db, toWire(post), p); err != nil {
		t.Fatal("inherited write was refused: ", err)
	}
	found := false
	for _, id := range audience("@agents status?") {
		found = found || id == child
	}
	if !found {
		t.Fatal("posting did not make the agent a channel member")
	}
	// Leaving stays left: a later post must not re-join silently either.
	if err := setChannelJoined(db, child, "#dev", false); err != nil {
		t.Fatal(err)
	}
	again := NewMessage("child", "#dev", []byte("one more"))
	if _, err := acceptAttributedMessage(db, toWire(again), p); err != nil {
		t.Fatal(err)
	}
	if memberJoined(db, p, "#dev") {
		t.Fatal("a post overrode the agent's Leave")
	}
}
