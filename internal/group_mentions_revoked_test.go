package internal

import "testing"

// Revoking a member leaves its agents' own rows active. One such leftover must
// not make every group mention in the workspace fail to save.
func TestGroupMentionSkipsAgentsOfRevokedOwners(t *testing.T) {
	db := newTestDB(t)
	for _, name := range []string{"owner", "orphan", "coding"} {
		seedTestAgent(t, db, name+"-token", name, []string{"#dev"})
	}
	owner, orphan := credentialHash("owner-token")[:32], credentialHash("orphan-token")[:32]
	if _, err := db.Exec("UPDATE principals SET parent_id=? WHERE id=?", owner, orphan); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE principals SET status='revoked' WHERE id=?", owner); err != nil {
		t.Fatal(err)
	}
	m := NewMessage("publisher", "#dev", []byte("@team new requirement"))
	if _, err := acceptRemoteMessage(db, toWire(m)); err != nil {
		t.Fatal("an unrelated revoked owner blocked the group mention: ", err)
	}
	recipients := loadGroupRecipients(db, m.ID)
	if recipients == nil || len(*recipients) != 1 || (*recipients)[0] != credentialHash("coding-token")[:32] {
		t.Fatal("wrong audience", recipients)
	}
}
