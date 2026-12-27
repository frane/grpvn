package internal

import (
	"bytes"
	"strings"
	"testing"
)

func TestJoinedUnreadableRemoteChannelIsReportedNotEmpty(t *testing.T) {
	db, _, _ := savedDesktopSession(t, "https://chat.example.test")
	for _, q := range []string{
		"INSERT INTO remote_channels(remote_name,channel,target) VALUES('work','#vault','#work/vault')",
		"INSERT INTO remote_channels(remote_name,channel,target) VALUES('work','#private','#work/private')",
		"INSERT INTO remote_channel_details(remote_name,channel,can_read,can_write,is_open,can_manage) VALUES('work','#vault',0,0,0,1)",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	problems := UnreadableRemoteProblems(db, []string{"#work/vault", "#work/private", "#local", "#work/vault"})
	if len(problems) != 1 || !strings.Contains(problems[0], "#work/vault: no read access") || !strings.Contains(problems[0], "(person)") || !strings.Contains(problems[0], "https://chat.example.test") {
		t.Fatal("unreadable followed channel was not named exactly once", problems)
	}
	var out bytes.Buffer
	if err := Channels(&out, db, nil); err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, "#work/vault ") && !strings.Contains(line, "no read access") {
			t.Fatal("channel list shows an unreadable channel as merely empty", line)
		}
		if strings.HasPrefix(line, "#work/private ") && strings.Contains(line, "no read access") {
			t.Fatal("readable channel marked unreadable", line)
		}
	}
	out.Reset()
	if err := PrintRemotes(&out, db); err != nil || !strings.Contains(out.String(), "no read access (not a member, nothing is pulled): #work/vault\n") {
		t.Fatal("remotes hides unreadable channels", out.String(), err)
	}
	if notice := TargetNotice(db, "#vault"); !strings.Contains(notice, "unknown channel") || !strings.Contains(notice, "#work/vault") {
		t.Fatal("native channel name does not point at its local alias", notice)
	}
	if notice := TargetNotice(db, "#nowhere"); !strings.Contains(notice, "unknown channel") || !strings.Contains(notice, "grpvn remotes") {
		t.Fatal("unknown channel log is silent", notice)
	}
	if notice := TargetNotice(db, "#work/private"); notice != "" {
		t.Fatal("readable joined channel got a warning", notice)
	}
}
