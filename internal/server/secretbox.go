package server

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The credentials the server has to present — a database's password
// (databases.password), a connection's key or refresh token
// (connections.secret) and its cached access token
// (connections.access_token) — cannot be hashed, so they are encrypted at
// rest with AES-256-GCM under SECRETS_KEY. A reader of the database or of a
// backup gets ciphertext; whoever holds the server's environment holds the
// key, so this guards the database, not a compromised server. Losing the key
// loses every stored credential: they have to be entered again.
//
// A sealed value is "v1:" + base64(nonce || ciphertext). Every value in those
// columns is sealed, the empty string included; one that is not is refused by
// openSecret rather than read as plaintext. SealStoredSecrets seals what an
// older build left plain, at boot.

const sealedPrefix = "v1:"

// secretsKeyEnv names the variable holding the key: 32 bytes, base64.
const secretsKeyEnv = "SECRETS_KEY"

// secretsAEAD builds the cipher from SECRETS_KEY. It is cheap, so it is built
// per call rather than cached, which keeps the environment the one source.
func secretsAEAD() (cipher.AEAD, error) {
	raw := os.Getenv(secretsKeyEnv)
	if raw == "" {
		return nil, fmt.Errorf("%s environment variable is required", secretsKeyEnv)
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("%s must be 32 random bytes, base64-encoded (openssl rand -base64 32)", secretsKeyEnv)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// CheckSecretsKey fails unless SECRETS_KEY is set and well-formed, so a
// misconfigured deploy refuses to start instead of failing on first use.
func CheckSecretsKey() error {
	_, err := secretsAEAD()
	return err
}

// sealSecret encrypts plain for storage.
func sealSecret(plain string) (string, error) {
	aead, err := secretsAEAD()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return sealedPrefix + base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte(plain), nil)), nil
}

// openSecret decrypts a value sealSecret produced. Anything else — a plain
// value, or one sealed under another key — is an error.
func openSecret(sealed string) (string, error) {
	if !strings.HasPrefix(sealed, sealedPrefix) {
		return "", errors.New("stored credential is not encrypted")
	}
	aead, err := secretsAEAD()
	if err != nil {
		return "", err
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, sealedPrefix))
	if err != nil || len(data) < aead.NonceSize() {
		return "", errors.New("stored credential is malformed")
	}
	plain, err := aead.Open(nil, data[:aead.NonceSize()], data[aead.NonceSize():], nil)
	if err != nil {
		return "", fmt.Errorf("stored credential does not decrypt (was %s changed?)", secretsKeyEnv)
	}
	return string(plain), nil
}

// SealStoredSecrets encrypts, in one transaction, every credential still held
// as plaintext — rows written before encryption existed. It runs at every
// boot and finds nothing once they are done.
func SealStoredSecrets(ctx context.Context, db *pgxpool.Pool) error {
	return sealStoredSecrets(ctx, db, 0)
}

// sealStoredSecrets is SealStoredSecrets for one user's rows when userID is
// not 0 — which tests use, since they share a database with other data.
func sealStoredSecrets(ctx context.Context, db *pgxpool.Pool, userID int64) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, c := range []struct{ table, column string }{
		{"databases", "password"},
		{"connections", "secret"},
		{"connections", "access_token"},
	} {
		if err := sealColumn(ctx, tx, c.table, c.column, userID); err != nil {
			return fmt.Errorf("encrypting %s.%s: %w", c.table, c.column, err)
		}
	}
	return tx.Commit(ctx)
}

func sealColumn(ctx context.Context, tx pgx.Tx, table, column string, userID int64) error {
	rows, err := tx.Query(ctx, fmt.Sprintf(
		`SELECT id, %s FROM %s WHERE %s NOT LIKE 'v1:%%' AND ($1 = 0 OR user_id = $1) FOR UPDATE`,
		column, table, column), userID)
	if err != nil {
		return err
	}
	type plain struct {
		id    int64
		value string
	}
	pending, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (plain, error) {
		var p plain
		return p, r.Scan(&p.id, &p.value)
	})
	if err != nil {
		return err
	}
	for _, p := range pending {
		sealed, err := sealSecret(p.value)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s = $1 WHERE id = $2`, table, column), sealed, p.id); err != nil {
			return err
		}
	}
	return nil
}
