// Package tickets implements one-time, doc-bound collaboration tickets in Redis.
// Redeem is an atomic GETDEL (single round trip, no Scylla LWT).
package tickets

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/Ajay01103/go-notion/notes/internal/apperr"
)

const (
	ticketTTL       = 60 * time.Second
	ticketKeyPrefix = "collab:ticket:"
)

type ticketPayload struct {
	UserID string `json:"user_id"`
	DocID  string `json:"doc_id"`
}

type Store struct {
	rdb *redis.Client
}

func New(rdb *redis.Client) *Store {
	return &Store{rdb: rdb}
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Issue creates a short-lived ticket bound to (userID, docID).
func (s *Store) Issue(ctx context.Context, userID, docID uuid.UUID) (string, error) {
	token, err := randomToken()
	if err != nil {
		return "", apperr.Internal("generate ticket", err)
	}
	val, err := json.Marshal(ticketPayload{UserID: userID.String(), DocID: docID.String()})
	if err != nil {
		return "", apperr.Internal("encode ticket", err)
	}
	if err := s.rdb.Set(ctx, ticketKeyPrefix+token, val, ticketTTL).Err(); err != nil {
		return "", apperr.Wrap(apperr.CodeUnavailable, "store ticket", err)
	}
	return token, nil
}

// Redeem atomically consumes the ticket and verifies it is bound to docID.
func (s *Store) Redeem(ctx context.Context, token string, docID uuid.UUID) (uuid.UUID, error) {
	if token == "" {
		return uuid.Nil, apperr.New(apperr.CodeForbidden, "ticket is required")
	}
	raw, err := s.rdb.GetDel(ctx, ticketKeyPrefix+token).Bytes()
	if errors.Is(err, redis.Nil) {
		return uuid.Nil, apperr.New(apperr.CodeForbidden, "ticket not found or already redeemed")
	}
	if err != nil {
		return uuid.Nil, apperr.Wrap(apperr.CodeUnavailable, "redeem ticket", err)
	}
	var p ticketPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return uuid.Nil, apperr.New(apperr.CodeForbidden, "invalid ticket")
	}
	if p.DocID != docID.String() {
		return uuid.Nil, apperr.New(apperr.CodeForbidden, "ticket is bound to another document")
	}
	userID, err := uuid.Parse(p.UserID)
	if err != nil {
		return uuid.Nil, apperr.New(apperr.CodeForbidden, "invalid ticket subject")
	}
	return userID, nil
}
