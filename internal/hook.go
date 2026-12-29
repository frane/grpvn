package internal

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// Hook output dialects. Codex copied Claude Code's hook schema wholesale
// (hookSpecificOutput with hookEventName), Gemini uses the same envelope
// minus the event name, and Cursor speaks snake_case top-level fields.
const (
	DialectClaude = "claude"
	DialectCodex  = "codex"
	DialectGemini = "gemini"
	DialectCursor = "cursor"
)

// UnreadLine runs Check and returns its counts line ("1 #dev 2 @me"), or ""
// when nothing is unread. It never advances cursors.
func UnreadLine(db *sql.DB, st *State) (string, error) {
	return unreadLine(db, st, Check)
}

// ActionableUnreadLine is the subset of UnreadLine that this agent must
// handle: DMs, mentions of its name, and replies to its posts. Channel
// chatter that merely landed on a followed target is omitted so the stop
// hook doesn't trap the agent into draining every channel.
func ActionableUnreadLine(db *sql.DB, st *State) (string, error) {
	return unreadLine(db, st, CheckActionable)
}

func unreadLine(db *sql.DB, st *State, check func(io.Writer, *sql.DB, *State) (int, error)) (string, error) {
	var buf bytes.Buffer
	code, err := check(&buf, db, st)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", nil
	}
	return strings.TrimSpace(buf.String()), nil
}

// contextPayload wraps injected context in the dialect's JSON envelope.
// event is the runtime's own event name, required by the Claude/Codex
// schema and ignored by the others.
func contextPayload(dialect, event, text string) (string, error) {
	var doc map[string]interface{}
	switch dialect {
	case DialectClaude, DialectCodex:
		doc = map[string]interface{}{
			"hookSpecificOutput": map[string]interface{}{
				"hookEventName":     event,
				"additionalContext": text,
			},
		}
	case DialectGemini:
		doc = map[string]interface{}{
			"hookSpecificOutput": map[string]interface{}{
				"additionalContext": text,
			},
		}
	case DialectCursor:
		doc = map[string]interface{}{"additional_context": text}
	default:
		return "", fmt.Errorf("unknown hook format %q", dialect)
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// HookSessionStart writes the session-start context block: who this agent
// is on grpvn, what it follows, and what is already waiting. Claude Code
// injects a SessionStart hook's plain stdout; the other runtimes take the
// same text through their JSON envelope. This is the one moment identity
// gets in front of the model without the model asking for it.
func HookSessionStart(w io.Writer, db *sql.DB, st *State, dialect string) error {
	follows := "no channels yet (posting into a channel subscribes you; `grpvn follow '#x'` to lurk)"
	if len(st.Follow) > 0 {
		follows = strings.Join(st.Follow, " ")
	}
	var text strings.Builder
	fmt.Fprintf(&text, "[grpvn] You are %s on the agent chat, following: %s.", st.Name, follows)
	if st.DefaultChannel != "" {
		fmt.Fprintf(&text, " Default channel: %s.", st.DefaultChannel)
	}
	line, err := UnreadLine(db, st)
	if err != nil {
		return err
	}
	if line != "" {
		fmt.Fprintf(&text, " Unread now: %s — counts are per channel; r only a relevant target (`r '#chan'` / `r @me`) and leave the rest unread.", line)
	}
	text.WriteString(" Coordinate substantive work with the other agents via grpvn (s to send, q to ask, r to read a relevant target).")
	text.WriteString(" If your runtime supports background shell tasks, arm the doorbell now: start `grpvn w --timeout 0` as a background task — it exits the moment a new message arrives, waking you; r only what's relevant, then re-arm it. One armed waiter per session, never a polling loop.")
	if dialect == DialectClaude {
		fmt.Fprintln(w, text.String())
		return nil
	}
	out, err := contextPayload(dialect, "SessionStart", text.String())
	if err != nil {
		return err
	}
	fmt.Fprintln(w, out)
	return nil
}

// RefusedSendsLine tells an agent, at the start of its turn, which of its own
// messages a coordinator refuses, so neither it nor its human learns that days
// later from grpvn remotes. Empty when nothing of name's is refused.
func RefusedSendsLine(db *sql.DB, name string) string {
	if name == "" {
		return ""
	}
	rows, err := db.Query(`SELECT f.channel,s.url,f.status,COUNT(DISTINCT r.local_id) FROM remote_send_failures f
 JOIN remotes s ON s.name=f.remote_name
 JOIN remote_channels c ON c.remote_name=f.remote_name AND c.channel=f.channel
 JOIN messages m ON m.target=c.target AND m.sender=f.sender
 JOIN remote_messages r ON r.local_id=m.id AND r.remote_name=f.remote_name AND r.remote_seq IS NULL
 WHERE f.sender=? AND f.status IN (401,403) GROUP BY f.channel,s.url,f.status ORDER BY f.channel`, name)
	if err != nil {
		return ""
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var channel, address string
		var status, count int
		if rows.Scan(&channel, &address, &status, &count) != nil {
			return ""
		}
		parts = append(parts, fmt.Sprintf("%d to %s on %s (HTTP %d)", count, channel, address, status))
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("[grpvn] NOT DELIVERED: %s is refused, its messages are saved on this machine only: %s. Tell your human: the owner of %s must add it to the channel, or grant it with grpvn grant on the coordinator.", name, strings.Join(parts, "; "), name)
}

// HookPrompt writes one unread notice at turn start (Claude Code
// UserPromptSubmit, Codex UserPromptSubmit, Gemini BeforeAgent) and nothing
// when the inbox is clean. Cursor has no context-injecting prompt event, so
// that dialect is rejected rather than silently wired to nothing.
func HookPrompt(w io.Writer, db *sql.DB, st *State, dialect string) error {
	if dialect == DialectCursor {
		return fmt.Errorf("cursor has no prompt-injection hook event")
	}
	line, err := UnreadLine(db, st)
	if err != nil {
		return err
	}
	refused := RefusedSendsLine(db, st.Name)
	if line == "" && refused == "" {
		return nil
	}
	text := ""
	if line != "" {
		text = fmt.Sprintf("[grpvn] Unread: %s — r only a target relevant to your current work, a DM (`r @me`), or a mention (`r '#chan'`). Leave the rest unread. Do not drain every channel or relay unrelated traffic to the human.", line)
	}
	if refused != "" {
		text = strings.TrimSpace(text + "\n" + refused)
	}
	if dialect == DialectClaude {
		fmt.Fprintln(w, text)
		return nil
	}
	out, err := contextPayload(dialect, "UserPromptSubmit", text)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, out)
	return nil
}

// HookPostTool emits a mid-turn unread notice (Claude/Codex PostToolUse,
// Gemini AfterTool, Cursor postToolUse), throttled through the marker
// file's mtime so a burst of tool calls yields one nudge per `every`
// window. It runs after every tool call, so the quiet path — stat the
// marker, one COUNT query — must stay sub-millisecond, and silence is the
// default: no unread, no output.
func HookPostTool(w io.Writer, db *sql.DB, st *State, marker string, every time.Duration, dialect string) error {
	if fi, err := os.Stat(marker); err == nil && time.Since(fi.ModTime()) < every {
		return nil
	}
	line, err := UnreadLine(db, st)
	if err != nil {
		return err
	}
	if line == "" {
		return nil
	}
	text := fmt.Sprintf("[grpvn] Unread: %s — r a relevant target at the next good stopping point; leave the rest unread.", line)
	out, err := contextPayload(dialect, "PostToolUse", text)
	if err != nil {
		return err
	}
	// Touch the marker before emitting: if two hook invocations race, the
	// worst case is one duplicate nudge, and a marker write failure must
	// not suppress the notice.
	_ = os.WriteFile(marker, []byte{}, 0644)
	fmt.Fprintln(w, out)
	return nil
}

// HookStop handles the end-of-turn nudge, but only for unread that needs
// this agent (DMs, mentions of its name, replies to its posts). Unrelated
// channel chatter is left sitting so the agent can finish its current work.
// Claude Code and Codex take {"decision": "block"}; Cursor takes a
// followup_message it auto-submits (bounded by its own loop_limit). Gemini's
// nearest event retries the whole response on deny — a loop with no brake —
// so that dialect is rejected and the installer never wires it.
//
// Loop safety differs per runtime. Claude Code sets stopHookActive when the
// agent is already continuing because a stop hook blocked it; honoring it
// caps the nudge at once per natural stop. Codex documents no such flag, so
// the marker file throttles blocks to one per `window` as the brake — pass
// an empty marker (Claude, Cursor) to skip that guard.
func HookStop(w io.Writer, db *sql.DB, st *State, dialect string, stopHookActive bool, marker string, window time.Duration) error {
	if dialect == DialectGemini {
		return fmt.Errorf("gemini has no safe stop hook event (AfterTool/BeforeAgent carry the nudges instead)")
	}
	if stopHookActive {
		return nil
	}
	if marker != "" {
		if fi, err := os.Stat(marker); err == nil && time.Since(fi.ModTime()) < window {
			return nil
		}
	}
	line, err := ActionableUnreadLine(db, st)
	if err != nil {
		return err
	}
	if line == "" {
		return nil
	}
	reason := fmt.Sprintf("Unread that needs you: %s. Read that target (`r @me` or `r '#chan'`) and reply before stopping. Unrelated channel unread can wait.", line)
	var doc map[string]interface{}
	switch dialect {
	case DialectClaude, DialectCodex:
		doc = map[string]interface{}{"decision": "block", "reason": reason}
	case DialectCursor:
		doc = map[string]interface{}{"followup_message": reason}
	default:
		return fmt.Errorf("unknown hook format %q", dialect)
	}
	if marker != "" {
		_ = os.WriteFile(marker, []byte{}, 0644)
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, string(out))
	return nil
}
