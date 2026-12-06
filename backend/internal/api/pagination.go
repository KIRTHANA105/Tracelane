package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const (
	DefaultLimit = 50
	MaxLimit     = 100
)

// Cursor marks a position in a list ordered by (created_at DESC, id DESC).
// Keyset pagination: the next page is "rows strictly after this key", so rows
// inserted while a client is paging never cause skips or duplicates (unlike
// OFFSET, where every insert shifts all later pages by one).
type Cursor struct {
	CreatedAt time.Time `json:"t"`
	ID        string    `json:"id"`
}

// Encode returns the opaque, URL-safe form of the cursor.
func (c Cursor) Encode() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeCursor parses a cursor produced by Encode. Any tampered or malformed
// value is rejected rather than silently restarting from the first page.
func DecodeCursor(s string) (Cursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Cursor{}, errors.New("cursor is not valid")
	}
	var c Cursor
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil || c.CreatedAt.IsZero() || !IsUUID(c.ID) {
		return Cursor{}, errors.New("cursor is not valid")
	}
	return c, nil
}

// PageRequest is a parsed ?limit=&cursor= pair.
type PageRequest struct {
	Limit int
	After *Cursor
}

// PageInfo is returned with every list response. NextCursor is null on the last page.
type PageInfo struct {
	Limit      int     `json:"limit"`
	NextCursor *string `json:"next_cursor"`
}

// List is the envelope for every paginated list response.
type List[T any] struct {
	Data []T      `json:"data"`
	Page PageInfo `json:"page"`
}

// NewList builds a page from rows fetched with LIMIT limit+1: the extra row,
// if present, only proves another page exists and is dropped.
func NewList[T any](rows []T, limit int, key func(T) Cursor) List[T] {
	out := List[T]{Data: rows, Page: PageInfo{Limit: limit}}
	if len(rows) > limit {
		out.Data = rows[:limit]
		next := key(out.Data[limit-1]).Encode()
		out.Page.NextCursor = &next
	}
	if out.Data == nil {
		out.Data = []T{} // always a JSON array, never null
	}
	return out
}
