package internal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

// Only an exact retry can recover a rotated token response. The client saves
// its random request key before sending. Receipts contain encrypted secrets;
// decrypting requires both the original refresh token and that request key.
// A spent token alone cannot obtain its successor, and revocation still wins.
func refreshReceiptCipher(refresh, request string) (cipher.AEAD, error) {
	key := sha256.Sum256([]byte("grpvn/oauth-refresh-receipt/v1\x00" + refresh + "\x00" + request))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func validRefreshRequestKey(key string) bool {
	b, err := base64.RawURLEncoding.DecodeString(key)
	return err == nil && len(b) == 32
}

func saveRefreshReceipt(tx dbtx, refresh, request, client, resource, principal, scope string, tokens humanTokens, expires int64) error {
	aead, err := refreshReceiptCipher(refresh, request)
	if err != nil {
		return err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err = io.ReadFull(rand.Reader, nonce); err != nil {
		return err
	}
	plain, err := json.Marshal(tokens)
	if err != nil {
		return err
	}
	sealed := aead.Seal(nonce, nonce, plain, []byte(client+"\x00"+resource))
	if _, err = tx.Exec("DELETE FROM oauth_refresh_receipts WHERE next_refresh_hash=? OR expires_at<=?", credentialHash(refresh), time.Now().UnixMilli()); err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO oauth_refresh_receipts(refresh_hash,request_hash,client_id,resource,principal_id,scope,sealed_response,next_access_hash,next_refresh_hash,access_expires_at,expires_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)", credentialHash(refresh), credentialHash(request), client, resource, principal, scope, base64.RawStdEncoding.EncodeToString(sealed), credentialHash(tokens.Access), credentialHash(tokens.Refresh), time.Now().Add(time.Duration(tokens.Expires)*time.Second).UnixMilli(), expires)
	return err
}

func replayRefreshReceipt(tx dbtx, refresh, request, client, resource string) (humanTokens, string, error) {
	var sealed, scope string
	var accessExpiry int64
	err := tx.QueryRow("SELECT r.sealed_response,r.scope,r.access_expires_at FROM oauth_refresh_receipts r JOIN principals p ON p.id=r.principal_id JOIN oauth_refresh f ON f.secret_hash=r.next_refresh_hash JOIN credential_expiry a ON a.credential_hash=r.next_access_hash WHERE r.refresh_hash=? AND r.request_hash=? AND r.client_id=? AND r.resource=? AND r.expires_at>? AND f.expires_at>? AND a.expires_at>0 AND p.status='active'", credentialHash(refresh), credentialHash(request), client, resource, time.Now().UnixMilli(), time.Now().UnixMilli()).Scan(&sealed, &scope, &accessExpiry)
	if err != nil {
		return humanTokens{}, "", err
	}
	aead, err := refreshReceiptCipher(refresh, request)
	if err != nil {
		return humanTokens{}, "", err
	}
	data, err := base64.RawStdEncoding.DecodeString(sealed)
	if err != nil || len(data) < aead.NonceSize() {
		return humanTokens{}, "", fmt.Errorf("invalid refresh receipt")
	}
	plain, err := aead.Open(nil, data[:aead.NonceSize()], data[aead.NonceSize():], []byte(client+"\x00"+resource))
	if err != nil {
		return humanTokens{}, "", err
	}
	var tokens humanTokens
	if err = json.Unmarshal(plain, &tokens); err != nil {
		return humanTokens{}, "", err
	}
	// An app may have been offline longer than the access token's lifetime.
	// Return the durable successor with zero lifetime; it can rotate again.
	tokens.Expires = max(0, (accessExpiry-time.Now().UnixMilli())/1000)
	return tokens, scope, nil
}

func revokeRefreshReceipt(tx dbtx, hash, client string) error {
	var access, refresh string
	err := tx.QueryRow("SELECT next_access_hash,next_refresh_hash FROM oauth_refresh_receipts WHERE refresh_hash=? AND client_id=?", hash, client).Scan(&access, &refresh)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE credential_expiry SET expires_at=0 WHERE credential_hash=?", access); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM oauth_refresh WHERE secret_hash=? AND client_id=?", refresh, client); err != nil {
		return err
	}
	_, err = tx.Exec("DELETE FROM oauth_refresh_receipts WHERE refresh_hash=? AND client_id=?", hash, client)
	return err
}
