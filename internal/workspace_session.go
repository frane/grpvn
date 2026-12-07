package internal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

var errWorkspaceSignIn = errors.New("Sign in to this workspace again")
var errRefreshResponseExpired = errors.New("the recovered access token needs refreshing")

func workspaceSessionStatus(db dbtx, server string) string {
	var status string
	_ = db.QueryRow("SELECT c.status FROM local_credentials c JOIN remote_human_sessions h ON h.server_id=c.server_id WHERE c.server_id=? AND c.agent_name=''", server).Scan(&status)
	return status
}
func workspaceNeedsSignIn(db dbtx, server string) bool {
	status := workspaceSessionStatus(db, server)
	return status == "signed_out" || status == "reauth_required"
}
func workspaceLocked(db dbtx, alias string) bool {
	var status string
	_ = db.QueryRow("SELECT c.status FROM remotes r JOIN local_credentials c ON c.server_id=r.server_id AND c.agent_name='' JOIN remote_human_sessions h ON h.server_id=r.server_id WHERE r.name=?", alias).Scan(&status)
	return status == "signed_out" || status == "reauth_required"
}
func workspaceError(w http.ResponseWriter, alias string, err error) {
	var failure *remoteHTTPError
	if errors.Is(err, errWorkspaceSignIn) || errors.As(err, &failure) && failure.Status == 401 {
		writeJSON(w, 409, map[string]any{"error": "Sign in to this workspace again to continue.", "code": "workspace_sign_in_required", "workspace": alias})
		return
	}
	if errors.As(err, &failure) && failure.Status >= 400 && failure.Status < 500 {
		apiError(w, failure.Status, failure.Message)
		return
	}
	writeJSON(w, 503, map[string]any{"error": "Cannot reach this workspace right now. Check your connection and try again.", "code": "workspace_unavailable", "workspace": alias})
}

// Every process uses the same short lease because refresh tokens rotate once.
// Network I/O is outside the database transaction; sign-out wins via the token CAS.
func refreshHumanRemote(ctx context.Context, db *sql.DB, remote *Remote, force ...bool) error {
	for i := 0; i < 2; i++ {
		err := refreshHumanRemoteAttempt(ctx, db, remote, force...)
		if !errors.Is(err, errRefreshResponseExpired) {
			return err
		}
	}
	return fmt.Errorf("Workspace refresh is temporarily unavailable; try again")
}

func refreshHumanRemoteAttempt(ctx context.Context, db *sql.DB, remote *Remote, force ...bool) error {
	var currentToken, status string
	var validUntil int64
	err := db.QueryRow("SELECT c.credential,c.status,h.expires_at FROM remote_human_sessions h JOIN local_credentials c ON c.server_id=h.server_id AND c.agent_name='' WHERE h.server_id=?", remote.ServerID).Scan(&currentToken, &status, &validUntil)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if status == "signed_out" || status == "reauth_required" {
		return errWorkspaceSignIn
	}
	if validUntil > time.Now().Add(time.Minute).UnixMilli() && (len(force) == 0 || !force[0] || currentToken != remote.Token) {
		remote.Token = currentToken
		return nil
	}
	owner, err := newCredential()
	if err != nil {
		return err
	}
	var client, refresh, requestKey string
	for {
		tx, e := beginWrite(db)
		if e != nil {
			return e
		}
		var expires int64
		e = tx.QueryRow("SELECT client_id,refresh_token,expires_at FROM remote_human_sessions WHERE server_id=?", remote.ServerID).Scan(&client, &refresh, &expires)
		if e == sql.ErrNoRows {
			tx.Rollback()
			return nil
		}
		if e != nil {
			tx.Rollback()
			return e
		}
		if workspaceNeedsSignIn(tx, remote.ServerID) {
			tx.Rollback()
			return errWorkspaceSignIn
		}
		var token string
		e = tx.QueryRow("SELECT credential FROM local_credentials WHERE server_id=? AND agent_name=''", remote.ServerID).Scan(&token)
		if e != nil {
			tx.Rollback()
			return e
		}
		if expires > time.Now().Add(time.Minute).UnixMilli() && (len(force) == 0 || !force[0] || token != remote.Token) {
			remote.Token = token
			tx.Rollback()
			return nil
		}
		if refresh == "" {
			tx.Rollback()
			return errWorkspaceSignIn
		}
		now := time.Now().UnixMilli()
		result, e := tx.Exec("INSERT INTO human_refresh_leases(server_id,owner,lease_until) VALUES(?,?,?) ON CONFLICT(server_id) DO UPDATE SET owner=excluded.owner,lease_until=excluded.lease_until WHERE human_refresh_leases.lease_until<=?", remote.ServerID, owner, now+15000, now)
		if e != nil {
			tx.Rollback()
			return e
		}
		n, _ := result.RowsAffected()
		if n > 0 {
			_, e = tx.Exec("INSERT INTO human_refresh_attempts(server_id,refresh_hash,request_key) VALUES(?,?,?) ON CONFLICT(server_id) DO UPDATE SET refresh_hash=excluded.refresh_hash,request_key=excluded.request_key WHERE human_refresh_attempts.refresh_hash<>excluded.refresh_hash", remote.ServerID, credentialHash(refresh), owner)
			if e == nil {
				e = tx.QueryRow("SELECT request_key FROM human_refresh_attempts WHERE server_id=?", remote.ServerID).Scan(&requestKey)
			}
			if e != nil {
				tx.Rollback()
				return e
			}
		}
		if e = tx.Commit(); e != nil {
			return e
		}
		if n > 0 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	defer db.Exec("DELETE FROM human_refresh_leases WHERE server_id=? AND owner=?", remote.ServerID, owner)
	var tokens humanTokens
	err = connectHTTP(ctx, "POST", remote.URL+"/oauth/token", url.Values{"grant_type": {"refresh_token"}, "client_id": {client}, "refresh_token": {refresh}, "resource": {remote.URL + "/mcp"}}, &tokens, requestKey)
	if err != nil {
		if errors.Is(err, errWorkspaceSignIn) {
			_, _ = db.Exec("UPDATE local_credentials SET status='reauth_required' WHERE server_id=? AND agent_name='' AND status<>'signed_out' AND EXISTS(SELECT 1 FROM remote_human_sessions WHERE server_id=? AND refresh_token=?)", remote.ServerID, remote.ServerID, refresh)
			_ = TouchChatMetadata(db)
		}
		return err
	}
	if tokens.Access == "" || tokens.Refresh == "" || tokens.Expires < 0 {
		return fmt.Errorf("Workspace returned an invalid sign-in response")
	}
	tx, err := beginWrite(db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.Exec("UPDATE remote_human_sessions SET refresh_token=?,expires_at=? WHERE server_id=? AND refresh_token=? AND EXISTS(SELECT 1 FROM human_refresh_leases WHERE server_id=? AND owner=?)", tokens.Refresh, time.Now().Add(time.Duration(tokens.Expires)*time.Second).UnixMilli(), remote.ServerID, refresh, remote.ServerID, owner)
	if err != nil {
		return err
	}
	n, _ := result.RowsAffected()
	if n != 1 {
		if workspaceNeedsSignIn(tx, remote.ServerID) {
			return errWorkspaceSignIn
		}
		return fmt.Errorf("Workspace refresh changed in another process; try again")
	}
	if _, err = tx.Exec("UPDATE local_credentials SET credential=?,status='active' WHERE server_id=? AND agent_name='' AND status<>'signed_out'", tokens.Access, remote.ServerID); err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE remotes SET token=? WHERE server_id=?", tokens.Access, remote.ServerID); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM human_refresh_attempts WHERE server_id=? AND refresh_hash=?", remote.ServerID, credentialHash(refresh)); err != nil {
		return err
	}
	if err = tx.Commit(); err == nil {
		remote.Token = tokens.Access
		if tokens.Expires == 0 {
			return errRefreshResponseExpired
		}
	}
	return err
}

func (s *webServer) workspaceRequest(ctx context.Context, remote Remote, method, path string, input, output any) error {
	err := remoteRequest(ctx, remote, method, path, input, output)
	var failure *remoteHTTPError
	if errors.As(err, &failure) && failure.Status == 401 {
		if err = refreshHumanRemote(ctx, s.db, &remote, true); err != nil {
			return err
		}
		return remoteRequest(ctx, remote, method, path, input, output)
	}
	return err
}

func (s *webServer) signOutWorkspace(w http.ResponseWriter, r *http.Request, p *Principal, alias string) {
	if p == nil {
		apiError(w, 401, "Sign in to continue")
		return
	}
	remote, err := getRemote(s.db, alias)
	if err != nil {
		apiError(w, 404, "Workspace not found")
		return
	}
	tx, err := beginWrite(s.db)
	if err != nil {
		apiError(w, 500, "Could not sign out")
		return
	}
	defer tx.Rollback()
	var owner, refresh, access, client string
	err = tx.QueryRow("SELECT h.local_principal_id,h.refresh_token,h.client_id,c.credential FROM remote_human_sessions h JOIN local_credentials c ON c.server_id=h.server_id AND c.agent_name='' WHERE h.server_id=?", remote.ServerID).Scan(&owner, &refresh, &client, &access)
	if err != nil || owner != p.ID {
		apiError(w, 403, "This workspace belongs to another account")
		return
	}
	for _, change := range []struct {
		query string
		args  []any
	}{
		{"UPDATE local_credentials SET credential='',status='signed_out' WHERE server_id=? AND agent_name=''", []any{remote.ServerID}},
		{"UPDATE remote_human_sessions SET refresh_token='',expires_at=0 WHERE server_id=?", []any{remote.ServerID}},
		{"UPDATE remotes SET token='',last_error='' WHERE server_id=?", []any{remote.ServerID}},
		{"DELETE FROM human_refresh_leases WHERE server_id=?", []any{remote.ServerID}},
		{"DELETE FROM human_refresh_attempts WHERE server_id=?", []any{remote.ServerID}},
		{"UPDATE workspace_signins SET status='failed',detail='Signed out',verifier='' WHERE server_id=? AND local_principal_id=? AND status IN('waiting','connecting')", []any{remote.ServerID, p.ID}},
	} {
		if _, err = tx.Exec(change.query, change.args...); err != nil {
			apiError(w, 500, "Could not sign out")
			return
		}
	}
	if err = TouchChatMetadata(tx); err != nil {
		apiError(w, 500, "Could not sign out")
		return
	}
	if err = tx.Commit(); err != nil {
		apiError(w, 500, "Could not sign out")
		return
	}
	// Local sign-out succeeds offline. Revoke only this device's two tokens;
	// other browsers, people and agent profiles retain their access.
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	for _, token := range []string{access, refresh} {
		if token != "" {
			var result map[string]any
			_ = connectHTTP(ctx, "POST", remote.URL+"/oauth/revoke", url.Values{"token": {token}, "client_id": {client}}, &result)
		}
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
