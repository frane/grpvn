package internal

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

var syncHTTPClient = &http.Client{
	Timeout: 5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return fmt.Errorf("coordinator redirects are not supported; connect to its final URL")
	},
}

func remoteServerInfo(ctx context.Context, remote Remote, info *serverInfo) error {
	err := remoteRequest(ctx, remote, "GET", "/v1/server", nil, info)
	var failure *remoteHTTPError
	if errors.As(err, &failure) && (failure.Status == http.StatusNotFound || failure.Status == http.StatusUnauthorized) {
		// Older private coordinators authenticate unknown paths before returning
		// 404, hence the 401 compatibility case.
		return remoteRequest(ctx, remote, "GET", "/v1/info", nil, info)
	}
	return err
}

func remoteRequest(ctx context.Context, remote Remote, method, path string, input, output any) error {
	if err := remoteRequestSlot(ctx, remote); err != nil {
		return err
	}
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, remote.URL+path, body)
	if err != nil {
		return err
	}
	if remote.Token != "" {
		req.Header.Set("Authorization", "Bearer "+remote.Token)
	}
	if remote.ServerID != "" {
		req.Header.Set("X-Grpvn-Server", remote.ServerID)
	}
	req.Header.Set("Accept", "application/json")
	if path == "/mcp" {
		req.Header.Set("Accept", "application/json, text/event-stream")
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := syncHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var failure struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&failure)
		if len(failure.Error) > 512 {
			failure.Error = failure.Error[:512]
		}
		return &remoteHTTPError{Status: resp.StatusCode, Message: failure.Error, RetryAt: retryAfter(resp.Header.Get("Retry-After"), time.Now())}
	}
	// The largest page is 100 fully escaped 64 KiB messages plus metadata.
	dec := json.NewDecoder(io.LimitReader(resp.Body, 6*MaxBodyBytes*syncPageSize+1024*1024))
	if err := dec.Decode(output); err != nil {
		return fmt.Errorf("invalid coordinator response: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("invalid coordinator response: expected one JSON value")
	}
	return nil
}

type SyncStats struct {
	Pushed int
	Pulled int
}

// SyncRemotes syncs sources independently. No network request holds a DB
// transaction, and a slow/broken source cannot prevent another syncing.
func SyncRemotes(ctx context.Context, db *sql.DB, name string) (SyncStats, error) {
	return syncScheduled(ctx, db, name, time.Second, true)
}

// SyncTarget is an explicit history request, including a channel the human
// has left. It uses the same coordinator lease, pacing and delivery cursor.
func SyncTarget(ctx context.Context, db *sql.DB, target string) error {
	if alias, _, direct := splitRemoteDMTarget(target); direct {
		_, err := SyncRemotes(ctx, db, alias)
		return err
	}
	alias, _, ok := splitRemoteTarget(target)
	if !ok {
		return nil
	}
	remote, err := getRemote(db, alias)
	if err != nil {
		return err
	}
	remote.DB = db
	owner, claimed, err := claimSync(db, *remote, true, time.Now())
	if err != nil {
		return err
	}
	if !claimed {
		return nil
	}
	run, cancel := context.WithTimeout(ctx, maxSyncDuration)
	defer cancel()
	var stats SyncStats
	err = refreshHumanRemote(run, db, remote)
	if err == nil {
		channels, readErr := RemoteChannels(db, alias)
		err = readErr
		if err == nil {
			for _, channel := range channels {
				if channel.Target != target {
					continue
				}
				stats.Pulled, err = pullBatch(*remote, db, func(request syncBatchRequest, response *syncBatchResponse) error {
					return remoteRequest(run, *remote, "POST", "/v1/sync", request, response)
				}, []RemoteChannel{channel})
				break
			}
		}
	}
	if err == nil {
		err = syncRemoteFiles(run, db, *remote)
	}
	finishErr := finishSync(db, *remote, owner, time.Second, stats, err)
	return errors.Join(err, finishErr)
}

func syncScheduled(ctx context.Context, db *sql.DB, name string, base time.Duration, force bool) (SyncStats, error) {
	remotes, err := ListRemotes(db)
	if err != nil {
		return SyncStats{}, err
	}
	for i := range remotes {
		credential, err := localCredential(db, remotes[i].ServerID, "")
		if err != nil {
			return SyncStats{}, err
		}
		remotes[i].Token, remotes[i].MemberID = credential.Secret, credential.ID
	}
	if name != "" {
		found := false
		for _, remote := range remotes {
			if remote.Name == name {
				remotes, found = []Remote{remote}, true
				break
			}
		}
		if !found {
			return SyncStats{}, fmt.Errorf("unknown remote %q", name)
		}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var total SyncStats
	var failures []error
	slots := make(chan struct{}, 4)
	for _, remote := range remotes {
		remote.retrySends = force
		if workspaceNeedsSignIn(db, remote.ServerID) {
			if force && name != "" {
				return total, errWorkspaceSignIn
			}
			continue
		}
		wg.Go(func() {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-slots }()
			remote.DB = db
			owner, acquired, claimErr := claimSync(db, remote, force, time.Now())
			if claimErr != nil {
				mu.Lock()
				failures = append(failures, claimErr)
				mu.Unlock()
				return
			}
			if !acquired {
				return
			}
			runCtx, cancel := context.WithTimeout(ctx, maxSyncDuration)
			stats, syncErr := syncRemote(runCtx, db, remote)
			cancel()
			saveErr := finishSync(db, remote, owner, base, stats, syncErr)
			mu.Lock()
			defer mu.Unlock()
			total.Pushed += stats.Pushed
			total.Pulled += stats.Pulled
			if err := errors.Join(syncErr, saveErr); err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", remote.Name, err))
			}
		})
	}
	wg.Wait()
	sort.Slice(failures, func(i, j int) bool { return failures[i].Error() < failures[j].Error() })
	return total, errors.Join(failures...)
}

// SyncAvailable bounds automatic command/hook sync. Failure leaves the
// cached log usable and queued sends intact; explicit sync reports errors.
func SyncAvailable(ctx context.Context, db *sql.DB) (SyncStats, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if running, err := DaemonRunning(ctx, db); err != nil || running {
		return SyncStats{}, err
	}
	return SyncDue(ctx, db, "", time.Second)
}

func syncRemote(ctx context.Context, db *sql.DB, remote Remote) (SyncStats, error) {
	var stats SyncStats
	if err := refreshHumanRemote(ctx, db, &remote); err != nil {
		return stats, err
	}
	credential, err := localCredential(db, remote.ServerID, "")
	if err != nil {
		return stats, err
	}
	if credential.Status == "pending" {
		channels, err := RemoteChannels(db, remote.Name)
		if err != nil {
			return stats, err
		}
		var requested []string
		for _, channel := range channels {
			requested = append(requested, channel.Channel)
		}
		p, err := registerRemote(ctx, db, &remote, "", requested)
		if err != nil {
			return stats, err
		}
		if p.Status != "active" {
			return stats, &remoteHTTPError{Status: 403, Message: "Waiting for workspace admission"}
		}
	}
	var failures []error
	if err := refreshWorkspaceMetadata(ctx, db, remote); err != nil {
		failures = append(failures, err)
	}
	if direct, err := syncDirectMessages(ctx, db, remote); err != nil {
		failures = append(failures, err)
	} else {
		stats.Pushed += direct.Pushed
		stats.Pulled += direct.Pulled
	}
	if err := syncWorkspacePreferences(ctx, db, remote); err != nil {
		failures = append(failures, err)
	}
	pushed, err := pushOutgoing(ctx, db, remote)
	stats.Pushed += pushed
	if err != nil {
		failures = append(failures, err)
	}
	channels, err := RemoteChannels(db, remote.Name)
	if err != nil {
		return stats, errors.Join(append(failures, err)...)
	}
	var humanOwner string
	if db.QueryRow("SELECT local_principal_id FROM remote_human_sessions WHERE server_id=?", remote.ServerID).Scan(&humanOwner) == nil {
		active := channels[:0]
		for _, channel := range channels {
			var read bool
			err := db.QueryRow("SELECT can_read FROM remote_channel_details WHERE remote_name=? AND channel=?", remote.Name, channel.Channel).Scan(&read)
			if (err == sql.ErrNoRows || read) && channelJoined(db, humanOwner, channel.Target) {
				active = append(active, channel)
			}
		}
		channels = active
	}
	pulled, err := pullBatch(remote, db, func(request syncBatchRequest, response *syncBatchResponse) error {
		return remoteRequest(ctx, remote, "POST", "/v1/sync", request, response)
	}, channels)
	stats.Pulled += pulled
	if err != nil {
		failures = append(failures, err)
	}
	if err := syncMessageActions(ctx, db, remote, channels); err != nil {
		failures = append(failures, err)
	}
	if err := syncRemoteFiles(ctx, db, remote); err != nil {
		failures = append(failures, err)
	}
	if err := syncHumanReads(ctx, db, remote, stats.Pulled > 0); err != nil {
		failures = append(failures, err)
	}
	return stats, errors.Join(failures...)
}

func pushOutgoing(ctx context.Context, db *sql.DB, remote Remote) (int, error) {
	pushed := 0
	var failures []error
	var after int64
	type route struct{ sender, channel string }
	denied := map[route]bool{}
	waiting := map[string]bool{}
	type blockedReplies struct {
		parents []string
		replies int
	}
	held := map[route]*blockedReplies{}
	var heldOrder []route
	// One line per sender/channel: a long refused thread must not bury the
	// actual refusal under hundreds of identical "waiting" diagnostics.
	summarize := func() []error {
		out := failures
		for _, key := range heldOrder {
			b := held[key]
			shown := b.parents
			more := ""
			if len(shown) > 3 {
				shown, more = shown[:3], fmt.Sprintf(" (+%d more)", len(b.parents)-3)
			}
			out = append(out, &outgoingBlockedError{fmt.Errorf("%s as %s: %d replies waiting for queued parent %s%s", key.channel, key.sender, b.replies, strings.Join(shown, ", "), more)})
		}
		return out
	}
	// Walk in commit order, retaining failed rows without making them the
	// head of every subsequent attempt. Independent senders/channels can
	// proceed, but a reply must never overtake its queued parent.
	for {
		if err := ctx.Err(); err != nil {
			return pushed, errors.Join(append(summarize(), err)...)
		}
		wire, localID, seq, err := nextOutgoingAfter(db, remote.Name, after)
		if err != nil {
			return pushed, errors.Join(append(summarize(), err)...)
		}
		if wire == nil {
			break
		}
		after = seq
		key := route{wire.Sender, wire.Target}
		if denied[key] {
			continue
		}
		if !remote.retrySends {
			if failure, status, err := pendingSendFailure(db, remote.Name, localID, wire.Sender, wire.Target); err != nil {
				return pushed, errors.Join(append(summarize(), err)...)
			} else if status != 0 {
				failures = append(failures, failure)
				if status == http.StatusUnauthorized || status == http.StatusForbidden {
					denied[key] = true
				}
				continue
			}
		}
		if wire.ParentID != nil {
			var pending bool
			if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM remote_messages WHERE remote_name=? AND remote_id=? AND remote_seq IS NULL)", remote.Name, *wire.ParentID).Scan(&pending); err != nil {
				return pushed, errors.Join(append(summarize(), err)...)
			}
			if pending {
				b := held[key]
				if b == nil {
					b = &blockedReplies{}
					held[key] = b
					heldOrder = append(heldOrder, key)
				}
				b.replies++
				if !waiting[key.sender+"\x00"+*wire.ParentID] {
					b.parents = append(b.parents, *wire.ParentID)
					waiting[key.sender+"\x00"+*wire.ParentID] = true
				}
				continue
			}
		}
		var ack wireMessage
		agent, err := agentRemote(ctx, db, remote, wire.Sender, wire.Target)
		if err == nil {
			err = remoteRequest(ctx, agent, "POST", "/v1/messages", wire, &ack)
		}
		if err != nil {
			detail := fmt.Errorf("%s as %s (message %s): %w", wire.Target, wire.Sender, wire.ID, err)
			var failure *remoteHTTPError
			if !errors.As(err, &failure) || failure.Status < 400 || failure.Status >= 500 || failure.Status == http.StatusRequestTimeout || failure.Status == http.StatusTooManyRequests {
				// Network failures, overload and rate limits affect the source.
				// Stop and let the existing durable backoff pace the retry.
				return pushed, errors.Join(append(summarize(), detail)...)
			}
			failures = append(failures, &outgoingBlockedError{detail})
			if err := retainSendFailure(db, remote.Name, localID, wire.Sender, wire.Target, failure.Status, detail); err != nil {
				return pushed, errors.Join(append(summarize(), err)...)
			}
			if failure.Status == http.StatusUnauthorized || failure.Status == http.StatusForbidden {
				// One permission check per sender/channel per pass, not one
				// request for every queued message that will be refused.
				denied[key] = true
			}
			continue
		}
		var humanID string
		if ack.PrincipalID != "" && agent.MemberID != "" && ack.PrincipalID != agent.MemberID {
			return pushed, errors.Join(append(summarize(), fmt.Errorf("coordinator acknowledged a different profile"))...)
		}
		if ack.PrincipalID != "" && ack.PrincipalID == agent.MemberID {
			// Names can change between upload and acknowledgement. The
			// authenticated profile ID, payload and thread must stay the same.
			wire.Sender = ack.Sender
		} else if db.QueryRow("SELECT principal_id FROM remote_human_sessions WHERE server_id=?", remote.ServerID).Scan(&humanID) == nil && ack.PrincipalID == humanID {
			wire.Sender = ack.Sender
		}
		if ack.Seq <= 0 || !sameWire(*wire, ack) {
			return pushed, errors.Join(append(summarize(), fmt.Errorf("coordinator acknowledged a different message"))...)
		}
		if _, err := db.Exec("UPDATE remote_messages SET remote_seq = ? WHERE remote_name = ? AND local_id = ? AND remote_seq IS NULL", ack.Seq, remote.Name, localID); err != nil {
			return pushed, errors.Join(append(summarize(), err)...)
		}
		if _, err := db.Exec("DELETE FROM remote_send_failures WHERE remote_name=? AND local_id=?", remote.Name, localID); err != nil {
			return pushed, errors.Join(append(summarize(), err)...)
		}
		pushed++
	}
	return pushed, errors.Join(summarize()...)
}

func nextOutgoing(db *sql.DB, name string) (*wireMessage, string, error) {
	wire, id, _, err := nextOutgoingAfter(db, name, 0)
	return wire, id, err
}

func nextOutgoingAfter(db *sql.DB, name string, after int64) (*wireMessage, string, int64, error) {
	var id, channel string
	var seq int64
	err := db.QueryRow(`SELECT m.id, rc.channel, m.seq FROM remote_messages rm
		JOIN messages m ON m.id = rm.local_id JOIN remote_channels rc ON rc.target = m.target
		WHERE rm.remote_name = ? AND rm.remote_seq IS NULL AND m.seq > ? ORDER BY m.seq LIMIT 1`, name, after).Scan(&id, &channel, &seq)
	if err == sql.ErrNoRows {
		return nil, "", 0, nil
	}
	if err != nil {
		return nil, "", 0, err
	}
	m, err := findMessageByID(db, id)
	if err != nil {
		return nil, "", 0, err
	}
	wire := attributedWire(db, m)
	wire.Seq, wire.Target = 0, channel
	if current, _, err := canonicalLocalAgent(db, wire.Sender); err != nil {
		return nil, "", 0, err
	} else {
		wire.Sender = current
	}
	translate := func(local string) (string, error) {
		var remoteID string
		err := db.QueryRow("SELECT remote_id FROM remote_messages WHERE remote_name = ? AND local_id = ?", name, local).Scan(&remoteID)
		return remoteID, err
	}
	if wire.ID, err = translate(m.ID); err != nil {
		return nil, "", 0, err
	}
	if wire.ChainRoot, err = translate(m.ChainRoot); err != nil {
		return nil, "", 0, err
	}
	if m.ParentID != nil {
		parent, err := translate(*m.ParentID)
		if err != nil {
			return nil, "", 0, err
		}
		wire.ParentID = &parent
	}
	if m.Correlation != nil {
		wire.Correlation = &wire.ID
	}
	return &wire, id, seq, nil
}

func queueRemoteMessage(db dbtx, m *Message) error {
	if err := JoinRemoteTargets(db, m.Target); err != nil {
		return err
	}
	var name, channel string
	err := db.QueryRow("SELECT remote_name, channel FROM remote_channels WHERE target = ?", m.Target).Scan(&name, &channel)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	wire := toWire(m)
	wire.Target = channel
	if err := validateWire(wire); err != nil {
		return err
	}
	_, err = db.Exec("INSERT INTO remote_messages (remote_name, remote_id, local_id) VALUES (?, ?, ?)", name, m.ID, m.ID)
	if err == nil {
		err = wakeRemote(db, name)
	}
	m.Pending = err == nil
	return err
}

// SendSynced commits locally first, then attempts delivery. A network
// failure is a queued acknowledgement, not a failed/ambiguous local write.
func SendSynced(ctx context.Context, db *sql.DB, sender, target, body, defaultChannel string, ask bool, key string) (*Message, bool, error) {
	m, replayed, err := SendIdempotent(db, sender, target, body, defaultChannel, ask, key)
	if err != nil {
		return nil, false, err
	}
	var name string
	err = db.QueryRow("SELECT remote_name FROM remote_messages WHERE local_id = ? AND remote_seq IS NULL", m.ID).Scan(&name)
	if err == sql.ErrNoRows {
		return m, replayed, nil
	}
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	running, err := DaemonRunning(ctx, db)
	if err != nil {
		return nil, false, err
	}
	if !running {
		_, _ = SyncDue(ctx, db, name, time.Second)
	} // status/error retained in remotes
	for {
		if err := db.QueryRow("SELECT remote_seq IS NULL FROM remote_messages WHERE local_id = ?", m.ID).Scan(&m.Pending); err != nil {
			return nil, false, err
		}
		// With a daemon, give its next pass a moment, so that a first send
		// reports a refusal instead of an optimistic "queued".
		if !m.Pending || !running || SendRefusal(db, m) != "" {
			return m, replayed, nil
		}
		select {
		case <-ctx.Done():
			return m, replayed, nil
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func importPage(db *sql.DB, remote string, channel RemoteChannel, page messagePage) (int, error) {
	if len(page.Messages) > syncPageSize {
		return 0, fmt.Errorf("coordinator page exceeds message limit")
	}
	last := channel.Position
	for _, wire := range page.Messages {
		if err := validateWire(wire); err != nil {
			return 0, err
		}
		if wire.Target != channel.Channel || wire.Seq <= last {
			return 0, fmt.Errorf("coordinator returned a different channel or unordered sequence")
		}
		last = wire.Seq
	}
	if page.Cursor != last {
		return 0, fmt.Errorf("coordinator cursor does not match its page")
	}
	if len(page.Messages) == 0 {
		return 0, nil
	}
	tx, err := beginWrite(db)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	pulled := 0
	for _, wire := range page.Messages {
		id, err := localRemoteID(tx, remote, wire.ID)
		if err != nil {
			return 0, err
		}
		var seq sql.NullInt64
		if err := tx.QueryRow("SELECT remote_seq FROM remote_messages WHERE remote_name = ? AND remote_id = ?", remote, wire.ID).Scan(&seq); err != nil {
			return 0, err
		}
		// A delivered mapping survives gc: do not resurrect retained history
		// when another process imports a stale/retried page.
		if seq.Valid {
			continue
		}
		m := wire.message()
		m.ID, m.Target = id, channel.Target
		if err := queueMessageFiles(tx, remote, channel.Target, wire.Body); err != nil {
			return 0, err
		}
		if wire.OwnerID != "" {
			var own string
			_ = tx.QueryRow("SELECT c.principal_id FROM local_credentials c JOIN remotes r ON r.server_id=c.server_id WHERE r.name=? AND c.agent_name=''", remote).Scan(&own)
			if own != wire.OwnerID {
				m.Sender = registeredSender(wire.Sender, wire.OwnerName, wire.OwnerID)
			}
			if _, err := tx.Exec("INSERT INTO remote_attributions(local_id,principal_id,owner_id,approved) VALUES(?,?,?,?) ON CONFLICT(local_id) DO UPDATE SET principal_id=excluded.principal_id,owner_id=excluded.owner_id,approved=excluded.approved", id, wire.PrincipalID, wire.OwnerID, wire.OwnerApproved); err != nil {
				return 0, err
			}
		}
		if wire.Automated {
			if _, err := tx.Exec("INSERT OR IGNORE INTO automated_messages(message_id,activation_id,hops) VALUES(?,?,1)", id, "remote:"+wire.ID); err != nil {
				return 0, err
			}
		}
		m.ChainRoot, err = localRemoteID(tx, remote, wire.ChainRoot)
		if err != nil {
			return 0, err
		}
		if wire.ParentID != nil {
			parent, err := localRemoteID(tx, remote, *wire.ParentID)
			if err != nil {
				return 0, err
			}
			m.ParentID = &parent
		}
		if wire.Correlation != nil {
			m.Correlation = &m.ID
		}
		existing, err := findMessageByID(tx, id)
		if err == sql.ErrNoRows {
			if err := m.save(tx); err != nil {
				return 0, err
			}
			pulled++
		} else if err != nil {
			return 0, err
		} else {
			before, after := toWire(existing), toWire(m)
			if remoteSenderMatches(tx, remote, existing.Sender, wire.PrincipalID) {
				after.Sender = before.Sender
			}
			if !sameWire(before, after) {
				return 0, fmt.Errorf("coordinator changed an immutable message")
			}
		}
		if _, err := tx.Exec("UPDATE remote_messages SET remote_seq = ? WHERE remote_name = ? AND remote_id = ?", wire.Seq, remote, wire.ID); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec("UPDATE remote_channels SET position = MAX(position, ?) WHERE remote_name = ? AND channel = ?", page.Cursor, remote, channel.Channel); err != nil {
		return 0, err
	}
	return pulled, tx.Commit()
}

func remoteSenderMatches(db dbtx, remote, sender, id string) bool {
	if id == "" {
		return false
	}
	current, _, err := canonicalLocalAgent(db, sender)
	if err != nil {
		return false
	}
	var expected string
	err = db.QueryRow(`SELECT c.principal_id FROM local_credentials c JOIN remotes r ON r.server_id=c.server_id
 WHERE r.name=? AND c.agent_name=?`, remote, current).Scan(&expected)
	return err == nil && expected == id
}

// Reserve mappings for thread references even when gc removed an ancestor
// from the coordinator. Mapping rows deliberately outlive log retention.
func localRemoteID(db dbtx, remote, id string) (string, error) {
	var local string
	err := db.QueryRow("SELECT local_id FROM remote_messages WHERE remote_name = ? AND remote_id = ?", remote, id).Scan(&local)
	if err == nil {
		return local, nil
	}
	if err != sql.ErrNoRows {
		return "", err
	}
	local = NewMessage("", "", nil).ID
	_, err = db.Exec("INSERT INTO remote_messages (remote_name, remote_id, local_id) VALUES (?, ?, ?)", remote, id, local)
	return local, err
}

func PendingRemoteCount(db *sql.DB, name string) (int, error) {
	var count int
	err := db.QueryRow(`SELECT COUNT(*) FROM remote_messages rm JOIN messages m ON m.id = rm.local_id
		WHERE rm.remote_name = ? AND rm.remote_seq IS NULL`, name).Scan(&count)
	return count, err
}

func RemoteChannelTarget(name, channel string) string { return remoteTarget(name, channel) }

// SyncErrorLine keeps automatic CLI warnings on one line.
func SyncErrorLine(err error) string { return strings.ReplaceAll(err.Error(), "\n", "; ") }
