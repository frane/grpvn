package internal

import "testing"

func TestRemoteHistoryIncludesOwnAndReadMessagesWithoutConsumingUnread(t *testing.T) {
	db := newTestDB(t)
	seedTestAgent(t, db, "alice-token", "alice", []string{"#work", "@*"})
	seedTestAgent(t, db, "bob-token", "bob", []string{"#private", "@*"})
	handler, err := CoordinatorHandler(db, CoordinatorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		value, failed := remoteTool(t, handler, "alice-token", name, args)
		if failed {
			t.Fatalf("%s: %v", name, value)
		}
		return value
	}
	root := call("send", map[string]any{"target": "#work", "body": "handoff"})["id"].(string)
	reply := call("send", map[string]any{"target": root, "body": "handoff update"})["id"].(string)
	unread := call("read", map[string]any{"target": "#work", "peek": true})
	if len(unread["messages"].([]any)) != 0 || unread["mode"] != "unread" || unread["has_history"] != true || unread["hint"] == nil {
		t.Fatal("own-only channel was presented as empty", unread)
	}
	for _, id := range []string{root, reply} {
		if len(call("read", map[string]any{"target": id, "peek": true})["messages"].([]any)) != 1 {
			t.Fatal("direct message lookup failed")
		}
	}
	history := call("read", map[string]any{"target": "#work", "mode": "history", "limit": 1})
	newest := history["messages"].([]any)
	if len(newest) != 1 || newest[0].(map[string]any)["id"] != reply || newest[0].(map[string]any)["chain_root"] != root || history["more"] != true {
		t.Fatal("history did not return the latest page", history)
	}
	older := call("read", map[string]any{"target": "#work", "mode": "history", "limit": 1, "before": history["next_before"]})
	if rows := older["messages"].([]any); len(rows) != 1 || rows[0].(map[string]any)["id"] != root || older["more"] != false {
		t.Fatal("older history page skipped or repeated a message", older)
	}
	identity := call("identity", nil)["id"].(string)
	var position int64
	_ = db.QueryRow("SELECT position FROM cursors WHERE agent_name=? AND target='#work'", identity).Scan(&position)
	if position != 0 {
		t.Fatal("history advanced an unread cursor", position)
	}
	incoming, err := Send(db, "peer", "#work", "new work", "", false)
	if err != nil {
		t.Fatal(err)
	}
	all := call("read", map[string]any{"target": "#work", "mode": "history"})["messages"].([]any)
	if len(all) != 3 || all[0].(map[string]any)["id"] != root || all[2].(map[string]any)["id"] != incoming.ID {
		t.Fatal("history was not in conversation order", all)
	}
	for _, peek := range []bool{true, false} {
		rows := call("read", map[string]any{"target": "#work", "peek": peek})["messages"].([]any)
		if len(rows) != 1 || rows[0].(map[string]any)["id"] != incoming.ID {
			t.Fatal("history consumed unread or included own posts in unread", rows)
		}
	}
	if len(call("read", map[string]any{"target": "#work"})["messages"].([]any)) != 0 {
		t.Fatal("normal read no longer advanced its cursor")
	}
	if len(call("read", map[string]any{"target": "#work", "mode": "history"})["messages"].([]any)) != 3 {
		t.Fatal("read cursor hid historical messages")
	}
	if _, failed := remoteTool(t, handler, "bob-token", "read", map[string]any{"target": "#work", "mode": "history"}); !failed {
		t.Fatal("history bypassed private channel membership")
	}
	if _, failed := remoteTool(t, handler, "bob-token", "read", map[string]any{"target": "@alice", "mode": "history"}); !failed {
		t.Fatal("history exposed another identity's inbox")
	}
	for _, args := range []map[string]any{{"target": "#work", "mode": "all"}, {"target": "#work", "before": 1}, {"target": "#work", "mode": "history", "before": -1}} {
		if _, failed := remoteTool(t, handler, "alice-token", "read", args); !failed {
			t.Fatal("invalid history pagination was silently ignored", args)
		}
	}
}
