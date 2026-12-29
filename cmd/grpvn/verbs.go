package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/frane/grpvn/internal"
)

// session is the shared preamble for every verb that touches the store:
// resolve identity, open the DB, and (once) move any pre-v2 cursors out of
// state.json into the cursors table. The caller owns closing the DB.
func session() (string, *internal.State, *sql.DB, error) {
	n, st, err := bootstrap()
	if err != nil {
		return "", nil, nil, err
	}
	db, err := internal.OpenDB()
	if err != nil {
		return "", nil, nil, err
	}
	n, err = internal.RefreshLocalStateIdentity(db, st, internal.ResolveStatePath(statePathFlag), n)
	if err != nil {
		db.Close()
		return "", nil, nil, err
	}
	if err := internal.MigrateLegacyCursors(db, st, internal.ResolveStatePath(statePathFlag)); err != nil {
		db.Close()
		return "", nil, nil, err
	}
	if _, err := internal.SyncAvailable(context.Background(), db); err != nil {
		fmt.Fprintln(os.Stderr, "warn: remote sync:", internal.SyncErrorLine(err))
	}
	return n, st, db, nil
}

func mustSession() (string, *internal.State, *sql.DB) {
	n, st, db, err := session()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return n, st, db
}

// unreadNotice prints pending unread to stderr after a non-reading verb, so
// an agent that only ever sends or greps still finds out something is
// waiting. Mirrors the MCP server's result suffix; errors are swallowed —
// a broken count must not fail the verb that ran.
func unreadNotice(db *sql.DB, st *internal.State) {
	line, err := internal.UnreadLine(db, st)
	if err != nil || line == "" {
		return
	}
	fmt.Fprintf(os.Stderr, "[grpvn] unread: %s — r only a relevant target (`grpvn r '#chan'` / `grpvn r @me`)\n", line)
}

var checkCmd = &cobra.Command{
	Use:     "check",
	Aliases: []string{"c"},
	Run: func(cmd *cobra.Command, args []string) {
		_, st, db := mustSession()
		defer db.Close()
		c, err := internal.Check(os.Stdout, db, st)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		os.Exit(c)
	},
}

var readCmd = &cobra.Command{
	Use:     "read [#channel|@me]...",
	Aliases: []string{"r"},
	Short:   "Print unread and mark it read",
	Long: `Prints unread messages and advances the cursor. With no argument this
drains every followed channel — agents should pass the relevant target
instead (` + "`grpvn r '#dev'`" + `, ` + "`grpvn r @me`" + `) and leave the rest unread.`,
	Run: func(cmd *cobra.Command, args []string) {
		_, st, db := mustSession()
		defer db.Close()
		c, err := internal.Read(os.Stdout, db, st, countFlag, true, tsFlag, fullFlag, humanFlag, colorFlag, args...)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		os.Exit(c)
	},
}

var peekCmd = &cobra.Command{
	Use:     "peek [#channel|@me]...",
	Aliases: []string{"p"},
	Short:   "Print unread without marking it read",
	Long: `Like read, but does not advance cursors. Pass a #channel or @me to peek
one target; omit to peek every followed channel.`,
	Run: func(cmd *cobra.Command, args []string) {
		_, st, db := mustSession()
		defer db.Close()
		c, err := internal.Read(os.Stdout, db, st, countFlag, false, tsFlag, fullFlag, humanFlag, colorFlag, args...)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		os.Exit(c)
	},
}

var idempotencyFlag string

var sendCmd = &cobra.Command{
	Use:     "send",
	Aliases: []string{"s"},
	Run: func(cmd *cobra.Command, args []string) {
		n, st, db := mustSession()
		defer db.Close()
		t, b, err := sendFileArgs(db, st.DefaultChannel, args)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		if b, err = expandStdinBody(b); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		if b, err = attachSendFiles(cmd.Context(), db, n, t, st.DefaultChannel, b, idempotencyFlag); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		m, replayed, err := internal.SendSynced(cmd.Context(), db, n, t, b, st.DefaultChannel, false, idempotencyFlag)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		fmt.Println(internal.FormatSendAck(m, replayed))
		internal.WriteConversationSource(cmd.ErrOrStderr(), db, m.Target)
		if refusal := internal.SendRefusal(db, m); refusal != "" {
			fmt.Fprintln(os.Stderr, "warning:", refusal)
		}
		autoFollow(db, st, m.Target)
		unreadNotice(db, st)
	},
}

var askCmd = &cobra.Command{
	Use:     "ask",
	Aliases: []string{"q"},
	Run: func(cmd *cobra.Command, args []string) {
		n, st, db := mustSession()
		defer db.Close()
		t, b, err := sendFileArgs(db, st.DefaultChannel, args)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		if b, err = expandStdinBody(b); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		if b, err = attachSendFiles(cmd.Context(), db, n, t, st.DefaultChannel, b, idempotencyFlag); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		m, _, err := internal.SendSynced(cmd.Context(), db, n, t, b, st.DefaultChannel, true, idempotencyFlag)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		fmt.Println(internal.FormatAskAck(m))
		internal.WriteConversationSource(cmd.ErrOrStderr(), db, m.Target)
		autoFollow(db, st, m.Target)
		unreadNotice(db, st)
	},
}

// autoFollow subscribes the sender to a channel it just posted into, so
// replies to its own messages can never land outside its unread. Warns
// instead of failing — the send already committed.
func autoFollow(db *sql.DB, st *internal.State, target string) {
	added, err := internal.AutoFollow(db, st, internal.ResolveStatePath(statePathFlag), target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warn: could not auto-follow %s: %v\n", target, err)
		return
	}
	if added {
		fmt.Fprintf(os.Stderr, "[grpvn] now following %s (posted into it)\n", target)
	}
}

var grepCmd = &cobra.Command{
	Use:     "grep <pattern> [#channel|@user]",
	Aliases: []string{"g"},
	Short:   "Search message history with a regex",
	Long: `Searches message bodies for an RE2 pattern.

The optional second argument is the search scope: one #channel or @user to
search instead of the default, which is your followed channels plus @me.
It is the CLI equivalent of the MCP g tool's "scope" argument.

Note that the global --scope flag is unrelated: it selects an *identity*
(project|host) and takes no channel name. Use "grpvn channels" to see which
channels exist.`,
	Args: cobra.MaximumNArgs(2),
	Run: func(cmd *cobra.Command, args []string) {
		n, st, db := mustSession()
		defer db.Close()
		pat := ""
		scope := ""
		if len(args) > 0 {
			pat = args[0]
		}
		if len(args) > 1 {
			scope = args[1]
		}
		if err := internal.Grep(os.Stdout, db, n, st.Follow, pat, scope, countFlag, st.DefaultChannel, tsFlag, fullFlag, humanFlag, colorFlag); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		unreadNotice(db, st)
	},
}

var channelsCmd = &cobra.Command{
	Use:     "channels",
	Aliases: []string{"ch"},
	Short:   "List every channel in the store, followed or not",
	Long: `Prints one line per channel: name, message count, time since the last
message, and "following" if you follow it. Unlike "grpvn follow", which
lists only your own subscriptions, this answers "what channels exist?".`,
	Run: func(cmd *cobra.Command, args []string) {
		_, st, db := mustSession()
		defer db.Close()
		if err := internal.Channels(os.Stdout, db, st.Follow); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		unreadNotice(db, st)
	},
}

var logCmd = &cobra.Command{
	Use:     "log [#channel|@user|ULID]",
	Aliases: []string{"l"},
	Short:   "Print the history of a target or thread",
	Long: `Prints every message in a #channel, an @user DM thread, or the reply chain
containing a message ULID prefix. With no argument it lists the channels
that exist, the same as "grpvn channels".`,
	Run: func(cmd *cobra.Command, args []string) {
		n, st, db := mustSession()
		defer db.Close()
		arg := ""
		if len(args) > 0 {
			arg = args[0]
		}
		if arg == "" {
			if err := internal.Channels(os.Stdout, db, st.Follow); err != nil {
				fmt.Fprintln(os.Stderr, "error:", err)
				os.Exit(1)
			}
			unreadNotice(db, st)
			return
		}
		if err := internal.Log(os.Stdout, db, n, arg, countFlag, st.DefaultChannel, tsFlag, fullFlag, humanFlag, colorFlag); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		if notice := internal.TargetNotice(db, arg); notice != "" {
			fmt.Fprintln(os.Stderr, "warning:", notice)
		}
		unreadNotice(db, st)
	},
}

var markCmd = &cobra.Command{
	Use:     "mark",
	Aliases: []string{"m"},
	Run: func(cmd *cobra.Command, args []string) {
		n, st, db := mustSession()
		defer db.Close()
		arg := ""
		if len(args) > 0 {
			arg = args[0]
		}
		if err := internal.Mark(os.Stdout, db, n, arg, deleteFlag, st.DefaultChannel, tsFlag, fullFlag, humanFlag, colorFlag); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		unreadNotice(db, st)
	},
}

var idCmd = &cobra.Command{
	Use:     "id",
	Aliases: []string{"i"},
	Run: func(cmd *cobra.Command, args []string) {
		n, _, err := bootstrap()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		internal.ID(os.Stdout, n)
	},
}

var initCmd = &cobra.Command{
	Use:     "init",
	Aliases: []string{"in"},
	Run: func(cmd *cobra.Command, args []string) {
		// Resolve the same way every other verb does (--state, then
		// $GRPVN_STATE, then ~/.grpvn/state.json). The historic cwd-relative
		// default produced a state file no other command would ever read.
		p := internal.ResolveStatePath(statePathFlag)
		n, err := internal.Init(p, asFlag, forceFlag)
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		fmt.Println(n)
	},
}

var gcOlderThanFlag time.Duration
var gcVacuumFlag bool

var gcCmd = &cobra.Command{
	Use:   "gc",
	Short: "Prune messages older than a cutoff",
	Long: `Deletes messages (and their bookmarks) older than --older-than from the
shared store. Retention is an operator decision: gc exists only on the CLI
and is deliberately not exposed to agents over MCP. Cursors survive pruning
unchanged. Pass --vacuum to compact the file afterwards.`,
	Run: func(cmd *cobra.Command, args []string) {
		db, err := internal.OpenDB()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer db.Close()
		if err := internal.Gc(os.Stdout, db, gcOlderThanFlag, gcVacuumFlag); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
	},
}

var (
	deleteFlag bool
	forceFlag  bool
)

// expandStdinBody replaces a literal "-" body with the contents of stdin.
// This lives in the CLI layer so the MCP server never reads its own
// transport stream.
func expandStdinBody(b string) (string, error) {
	if b != "-" {
		return b, nil
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, internal.MaxBodyBytes+1))
	if err != nil {
		return "", fmt.Errorf("read stdin: %w", err)
	}
	return string(data), nil
}

func parseSendArgs(db *sql.DB, def string, args []string) (string, string, error) {
	if len(args) == 0 {
		return "", "", fmt.Errorf("missing body")
	}
	f := args[0]
	if f == "-" {
		return "", "-", nil
	}
	if strings.HasPrefix(f, "#") || strings.HasPrefix(f, "@") {
		if len(args) < 2 {
			return "", "", fmt.Errorf("missing body")
		}
		return f, args[1], nil
	}
	_, _, err := internal.ResolveTarget(db, f, def)
	if err == nil {
		if len(args) < 2 {
			return "", "", fmt.Errorf("missing body")
		}
		return f, args[1], nil
	}
	// A first argument that does not resolve is taken as the body, so the
	// one-argument form can post prose to the default channel. An ambiguous
	// ID prefix is the one case where that guess is wrong and costly: the
	// caller clearly meant a reply, and demoting it to prose would post it
	// into the default channel instead of the thread.
	if errors.Is(err, internal.ErrAmbiguousPrefix) {
		return "", "", err
	}
	return "", f, nil
}

var followCmd = &cobra.Command{
	Use:     "follow",
	Aliases: []string{"f"},
	Short:   "List, add, or remove followed channels",
	Run: func(cmd *cobra.Command, args []string) {
		_, st, err := bootstrap()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		p := internal.ResolveStatePath(statePathFlag)
		if len(args) > 0 {
			switch args[0] {
			case "add":
				args = args[1:]
			case "rm", "remove", "del", "delete":
				args, deleteFlag = args[1:], true
			}
		}
		switch {
		case len(args) == 0:
			for _, f := range st.Follow {
				fmt.Println(f)
			}
		case deleteFlag:
			if len(args) < 1 {
				fmt.Fprintln(os.Stderr, "missing target")
				os.Exit(1)
			}
			st.Follow = removeString(st.Follow, args[0])
			if err := st.Save(p); err != nil {
				fmt.Fprintln(os.Stderr, "error:", err)
				os.Exit(1)
			}
		default:
			db, err := internal.OpenDB()
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			defer db.Close()
			if err := internal.JoinRemoteTargets(db, args...); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			for _, a := range args {
				if !strings.HasPrefix(a, "#") {
					fmt.Fprintln(os.Stderr, "follow targets must start with #")
					os.Exit(1)
				}
				if !containsString(st.Follow, a) {
					st.Follow = append(st.Follow, a)
				}
				if problem := internal.RemoteAccessProblem(db, a); problem != "" {
					fmt.Fprintln(os.Stderr, "warning:", problem)
				}
			}
			if err := st.Save(p); err != nil {
				fmt.Fprintln(os.Stderr, "error:", err)
				os.Exit(1)
			}
		}
	},
}

var defaultCmd = &cobra.Command{
	Use:     "default",
	Aliases: []string{"def"},
	Short:   "Get or set the default channel",
	Run: func(cmd *cobra.Command, args []string) {
		_, st, err := bootstrap()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if len(args) == 0 {
			if st.DefaultChannel != "" {
				fmt.Println(st.DefaultChannel)
			}
			return
		}
		ch := args[0]
		if !strings.HasPrefix(ch, "#") {
			fmt.Fprintln(os.Stderr, "default must be a #channel")
			os.Exit(1)
		}
		st.DefaultChannel = ch
		if err := st.Save(internal.ResolveStatePath(statePathFlag)); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
	},
}

func removeString(xs []string, v string) []string {
	out := xs[:0]
	for _, x := range xs {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

func containsString(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}
func init() {
	markCmd.Flags().BoolVarP(&deleteFlag, "delete", "d", false, "")
	followCmd.Flags().BoolVarP(&deleteFlag, "delete", "d", false, "")
	initCmd.Flags().BoolVarP(&forceFlag, "force", "f", false, "")
	sendCmd.Flags().StringVar(&idempotencyFlag, "idempotency", "", "retry key: a second send with the same key returns the original message instead of posting a duplicate")
	askCmd.Flags().StringVar(&idempotencyFlag, "idempotency", "", "retry key: a second ask with the same key returns the original question instead of posting a duplicate")
	gcCmd.Flags().DurationVar(&gcOlderThanFlag, "older-than", 0, "prune messages older than this (e.g. 720h)")
	gcCmd.Flags().BoolVar(&gcVacuumFlag, "vacuum", false, "compact the database file after pruning")
	_ = gcCmd.MarkFlagRequired("older-than")
	rootCmd.AddCommand(checkCmd, readCmd, peekCmd, sendCmd, askCmd, grepCmd, logCmd, channelsCmd, markCmd, idCmd, initCmd, followCmd, defaultCmd, gcCmd)
}
