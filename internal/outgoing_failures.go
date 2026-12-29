package internal

import (
	"database/sql"
	"fmt"
	"time"
)

// Message refusals are reported to the caller but do not put healthy reads
// and unrelated sends into the coordinator's network-failure cooldown.
type outgoingBlockedError struct{ cause error }

func (e *outgoingBlockedError) Error() string { return e.cause.Error() }
func (e *outgoingBlockedError) Unwrap() error { return e.cause }

func pendingSendFailure(db *sql.DB, remote, id, sender, channel string) (error, int, error) {
	var message string
	var status int
	err := db.QueryRow(`SELECT message,status FROM remote_send_failures WHERE remote_name=? AND retry_at>?
	 AND (local_id=? OR (sender=? AND channel=? AND status IN (401,403))) ORDER BY retry_at DESC LIMIT 1`, remote, time.Now().UnixMilli(), id, sender, channel).Scan(&message, &status)
	if err == sql.ErrNoRows {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	return &outgoingBlockedError{fmt.Errorf("%s", message)}, status, nil
}

func retainSendFailure(db *sql.DB, remote, id, sender, channel string, status int, failure error) error {
	var previous, previousStatus int
	var previousMessage string
	err := db.QueryRow("SELECT failures,status,message FROM remote_send_failures WHERE remote_name=? AND local_id=?", remote, id).Scan(&previous, &previousStatus, &previousMessage)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	delay := backoff(30*time.Second, previous, maxFailureInterval)
	_, err = db.Exec(`INSERT INTO remote_send_failures(remote_name,local_id,sender,channel,status,message,retry_at,failures) VALUES(?,?,?,?,?,?,?,?)
 ON CONFLICT(remote_name,local_id) DO UPDATE SET sender=excluded.sender,channel=excluded.channel,status=excluded.status,message=excluded.message,retry_at=excluded.retry_at,failures=excluded.failures`, remote, id, sender, channel, status, failure.Error(), time.Now().Add(delay).UnixMilli(), previous+1)
	if err == nil && (previousStatus != status || previousMessage != failure.Error()) {
		err = TouchChatMetadata(db)
	}
	return err
}

// SendRefusal explains a queued message whose sender the coordinator already
// refuses in that channel: who is refused where, and what its owner can do.
// Empty when nothing has refused it (yet).
func SendRefusal(db dbtx, m *Message) string {
	if m == nil || !m.Pending {
		return ""
	}
	var remote, channel, address, serverID string
	err := db.QueryRow(`SELECT r.remote_name,c.channel,s.url,s.server_id FROM remote_messages r JOIN messages m ON m.id=r.local_id
 JOIN remote_channels c ON c.target=m.target JOIN remotes s ON s.name=r.remote_name WHERE r.local_id=? AND r.remote_seq IS NULL`, m.ID).Scan(&remote, &channel, &address, &serverID)
	if err != nil {
		return ""
	}
	sender, _, err := canonicalLocalAgent(db, m.Sender)
	if err != nil {
		sender = m.Sender
	}
	var status int
	if db.QueryRow(`SELECT status FROM remote_send_failures WHERE remote_name=?
 AND (local_id=? OR (sender=? AND channel=? AND status IN (401,403))) ORDER BY retry_at DESC LIMIT 1`, remote, m.ID, sender, channel).Scan(&status) != nil {
		return ""
	}
	var profile string
	_ = db.QueryRow("SELECT COALESCE(principal_id,'') FROM local_credentials WHERE server_id=? AND agent_name=?", serverID, sender).Scan(&profile)
	who := sender
	if profile != "" {
		who += " (profile " + profile + ")"
	}
	switch status {
	case 401:
		return fmt.Sprintf("NOT DELIVERED: %s refuses the credential of %s (HTTP 401). The message is saved on this machine only; reconnect with grpvn connect.", address, who)
	case 403:
		grant := ""
		if profile != "" {
			grant = fmt.Sprintf(" Or on the coordinator: grpvn grant %s --channel '%s' --write", profile, channel)
		}
		return fmt.Sprintf("NOT DELIVERED: %s may not write to %s on %s (HTTP 403). The message is saved on this machine only and retried every few minutes. Its owner, or a manager of %s, can add it to %s in Grapevine.%s", who, channel, address, channel, channel, grant)
	}
	return fmt.Sprintf("NOT DELIVERED: %s refused this message (HTTP %d). It is saved on this machine only; see grpvn remotes.", address, status)
}

func pendingDelivery(db *sql.DB, id, sender string) map[string]string {
	var remote, channel string
	var parent sql.NullString
	err := db.QueryRow(`SELECT r.remote_name,c.channel,m.parent_id FROM remote_messages r JOIN messages m ON m.id=r.local_id
 JOIN remote_channels c ON c.target=m.target WHERE r.local_id=? AND r.remote_seq IS NULL`, id).Scan(&remote, &channel, &parent)
	if err != nil {
		return nil
	}
	if parent.Valid {
		var pending bool
		_ = db.QueryRow("SELECT EXISTS(SELECT 1 FROM remote_messages WHERE remote_name=? AND local_id=? AND remote_seq IS NULL)", remote, parent.String).Scan(&pending)
		if pending {
			return map[string]string{"label": "Waiting for earlier message", "detail": "The message this replies to has not reached the workspace yet. This reply will follow automatically."}
		}
	}
	current, _, err := canonicalLocalAgent(db, sender)
	if err != nil {
		return nil
	}
	var status int
	err = db.QueryRow(`SELECT status FROM remote_send_failures WHERE remote_name=?
 AND (local_id=? OR (sender=? AND channel=? AND status IN (401,403))) ORDER BY retry_at DESC LIMIT 1`, remote, id, current, channel).Scan(&status)
	if err != nil {
		return nil
	}
	if status == 401 {
		return map[string]string{"label": "Authorization required", "detail": "This participant's workspace authorization needs attention. The message is saved on this device."}
	}
	if status == 403 {
		return map[string]string{"label": "Channel access required", "detail": fmt.Sprintf("%s needs permission to post in %s. The message is saved and will be retried.", current, channel)}
	}
	return map[string]string{"label": "Delivery blocked", "detail": "The workspace refused this message. It remains saved on this device."}
}
