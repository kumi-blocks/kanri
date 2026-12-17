// Package idempotency replays the response of a write sent again with the same Idempotency-Key. The key and the
// response are stored in the transaction of the write, so a replay never sees a half-done change.
package idempotency

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"

	"github.com/kumi-blocks/kanri/internal/platform/pgtx"
)

// Request identifies a write: who sent it, which operation, the key and the hash of what was sent.
type Request struct {
	Subject     string
	Operation   string
	Key         string
	RequestHash string
}

type Store struct {
	db  *pgtx.DB
	now func() time.Time
}

func NewStore(db *pgtx.DB) *Store {
	return &Store{db: db, now: time.Now}
}

const (
	selectKey = `SELECT request_hash, response FROM idempotency_keys WHERE subject = $1 AND operation = $2 AND key = $3 FOR UPDATE`
	insertKey = `INSERT INTO idempotency_keys (subject, operation, key, request_hash, response, created_at) VALUES ($1, $2, $3, $4, $5, $6)`
)

// Run runs fn once per request: a repeat with the same hash gets the stored response, another hash gets KUMI-0008.
func Run[T any](ctx context.Context, s *Store, req Request, fn func(ctx context.Context) (T, error)) (T, error) {
	var out T
	if req.Key == "" {
		return out, errs.New(errs.IdempotencyKeyRequired, "")
	}
	err := s.db.RunInTx(ctx, func(ctx context.Context) error {
		tx, err := pgtx.ReadTx(ctx)
		if err != nil {
			return err
		}
		var hash string
		var stored []byte
		err = tx.QueryRow(ctx, selectKey, req.Subject, req.Operation, req.Key).Scan(&hash, &stored)
		switch {
		case err == nil && hash != req.RequestHash:
			return errs.New(errs.IdempotencyKeyReused, "")
		case err == nil:
			return json.Unmarshal(stored, &out)
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("idempotency: read key: %w", err)
		}
		if out, err = fn(ctx); err != nil {
			return err
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return fmt.Errorf("idempotency: encode response: %w", err)
		}
		_, err = tx.Exec(ctx, insertKey, req.Subject, req.Operation, req.Key, req.RequestHash, raw, s.now())
		if pgtx.IsUniqueViolation(err) {
			return errs.New(errs.IdempotencyInProgress, "")
		}
		return err
	})
	return out, err
}
