// Package idempotency implements Idempotency-Key handling shared by every
// endpoint that creates something financial (POST /payments,
// POST /accounts/{id}/liquidity). See docs/phase2-plan.md "Idempotency design".
//
//   - The key is claimed in the caller's database transaction, so it is stored
//     only if the request succeeds: a failed request (4xx) leaves no key behind
//     and the client can retry with the same key.
//   - INSERT ... ON CONFLICT DO NOTHING makes a concurrent request with the
//     same key wait for the first transaction, then replay (first committed)
//     or proceed (first rolled back). No "in progress" state is needed.
//   - The fingerprint covers method, path and the normalised request, so the
//     same key on a different endpoint, resource or body is rejected (422).
package idempotency

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"

	"github.com/clearset/backend/internal/api"
	"github.com/jackc/pgx/v5"
)

// Header is the request header carrying the key.
const Header = "Idempotency-Key"

// ReplayedHeader is set to "true" on responses that replay an earlier request.
const ReplayedHeader = "Idempotency-Replayed"

var keyRe = regexp.MustCompile(`^[\x21-\x7E]{1,255}$`)

// KeyFromRequest returns the request's Idempotency-Key, or a 400 if it is
// missing or malformed. what names the endpoint in the error message.
func KeyFromRequest(r *http.Request, what string) (string, error) {
	key := r.Header.Get(Header)
	if key == "" {
		return "", api.NewError(http.StatusBadRequest, "idempotency_key_required",
			"the Idempotency-Key header is required for "+what)
	}
	if !keyRe.MatchString(key) {
		return "", api.NewError(http.StatusBadRequest, "idempotency_key_invalid",
			"Idempotency-Key must be 1 to 255 printable ASCII characters without spaces")
	}
	return key, nil
}

// Fingerprint is the SHA-256 of method, path and the JSON form of the
// normalised request. normalized must marshal deterministically (a struct).
func Fingerprint(method, path string, normalized any) string {
	body, err := json.Marshal(normalized)
	if err != nil {
		panic(fmt.Sprintf("idempotency: fingerprint value does not marshal: %v", err)) // programming error
	}
	sum := sha256.Sum256([]byte(method + " " + path + "\n" + string(body)))
	return hex.EncodeToString(sum[:])
}

// Claim records key with its fingerprint inside tx. It returns replayRef != nil
// when the same key was already used with the same fingerprint (the caller
// returns the stored resource), and 422 idempotency_key_reused when it was
// used with a different one.
func Claim(ctx context.Context, tx pgx.Tx, key, hash string) (replayRef *string, err error) {
	tag, err := tx.Exec(ctx, `INSERT INTO idempotency_keys (key, request_hash) VALUES ($1, $2)
		ON CONFLICT (key) DO NOTHING`, key, hash)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 1 {
		return nil, nil
	}
	var storedHash string
	var ref *string
	if err := tx.QueryRow(ctx, `SELECT request_hash, response_reference FROM idempotency_keys WHERE key = $1`,
		key).Scan(&storedHash, &ref); err != nil {
		return nil, err
	}
	if storedHash != hash {
		return nil, api.NewError(http.StatusUnprocessableEntity, "idempotency_key_reused",
			"this Idempotency-Key was already used with a different request")
	}
	if ref == nil {
		// Keys are committed only together with their reference, so this is a bug.
		return nil, fmt.Errorf("idempotency key %q has no response reference", key)
	}
	return ref, nil
}

// Complete links a claimed key to the created resource's id, in the same tx.
func Complete(ctx context.Context, tx pgx.Tx, key, ref string) error {
	_, err := tx.Exec(ctx, `UPDATE idempotency_keys SET response_reference = $2 WHERE key = $1`, key, ref)
	return err
}
