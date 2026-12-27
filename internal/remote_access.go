package internal

import (
	"database/sql"
	"fmt"
	"strings"
)

// remoteReadable reports whether the workspace confirmed read access to a
// cached remote channel. Unknown metadata (older coordinators, no human
// session) counts as readable, matching the sync filter.
func remoteReadable(db dbtx, target string) (known, readable bool) {
	alias, channel, ok := splitRemoteTarget(target)
	if !ok {
		return false, true
	}
	err := db.QueryRow("SELECT can_read FROM remote_channel_details WHERE remote_name=? AND channel=?", alias, channel).Scan(&readable)
	if err != nil {
		return false, true
	}
	return true, readable
}

// RemoteAccessProblem explains why a joined remote channel stays empty. It is
// empty when the target is local, readable or unknown to the workspace.
func RemoteAccessProblem(db *sql.DB, target string) string {
	known, readable := remoteReadable(db, target)
	if !known || readable {
		return ""
	}
	alias, channel, _ := splitRemoteTarget(target)
	var address, account string
	_ = db.QueryRow("SELECT url FROM remotes WHERE name=?", alias).Scan(&address)
	_ = db.QueryRow("SELECT h.name FROM remote_human_sessions h JOIN remotes r ON r.server_id=h.server_id WHERE r.name=?", alias).Scan(&account)
	who := "this machine's workspace sign-in"
	if account != "" {
		who = fmt.Sprintf("this machine's workspace sign-in (%s)", account)
	}
	return fmt.Sprintf("%s: no read access; %s is not a member of %s on %s, so nothing is pulled. Ask a member of %s to invite it, or join it in Grapevine", target, who, channel, address, channel)
}

// UnreadableRemoteProblems checks followed targets after a sync, so a channel
// that can never be pulled is reported instead of looking empty and healthy.
func UnreadableRemoteProblems(db *sql.DB, targets []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, target := range targets {
		if seen[target] {
			continue
		}
		seen[target] = true
		if problem := RemoteAccessProblem(db, target); problem != "" {
			out = append(out, problem)
		}
	}
	return out
}

// TargetNotice explains an empty channel log: no access, or a channel this
// machine has never seen (for example a remote channel without a local alias).
func TargetNotice(db *sql.DB, target string) string {
	if !strings.HasPrefix(target, "#") {
		return ""
	}
	if problem := RemoteAccessProblem(db, target); problem != "" {
		return problem
	}
	var exists bool
	if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM messages WHERE target=?) OR EXISTS(SELECT 1 FROM remote_channels WHERE target=?)", target, target).Scan(&exists); err != nil || exists {
		return ""
	}
	hint := ""
	if _, _, remote := splitRemoteTarget(target); !remote {
		var aliases []string
		rows, err := db.Query("SELECT target FROM remote_channels WHERE channel=? ORDER BY target", target)
		if err == nil {
			for rows.Next() {
				var alias string
				if rows.Scan(&alias) == nil {
					aliases = append(aliases, alias)
				}
			}
			rows.Close()
		}
		if len(aliases) > 0 {
			hint = "; the remote channel is cached here as " + strings.Join(aliases, ", ")
		} else {
			hint = "; for a remote channel, run grpvn remotes to find its local #source/channel alias"
		}
	}
	return fmt.Sprintf("%s: unknown channel on this machine, no messages%s", target, hint)
}
