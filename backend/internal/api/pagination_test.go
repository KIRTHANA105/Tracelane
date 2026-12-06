package api

import (
	"encoding/base64"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCursorRoundTripKeepsMicroseconds(t *testing.T) {
	c := Cursor{CreatedAt: time.Date(2026, 12, 6, 10, 0, 0, 123456000, time.UTC), ID: "0b9d6a0e-2c1f-4c8e-9a51-3f3c1d2e4b5a"}
	got, err := DecodeCursor(c.Encode())
	if err != nil {
		t.Fatal(err)
	}
	if !got.CreatedAt.Equal(c.CreatedAt) || got.ID != c.ID {
		t.Fatalf("round trip: got %+v, want %+v", got, c)
	}
}

func TestDecodeCursorRejectsTampering(t *testing.T) {
	b64 := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for name, s := range map[string]string{
		"not base64":   "!!!",
		"not json":     b64("hello"),
		"missing id":   b64(`{"t":"2026-12-06T10:00:00Z"}`),
		"bad uuid":     b64(`{"t":"2026-12-06T10:00:00Z","id":"1; DROP TABLE payments"}`),
		"missing time": b64(`{"id":"0b9d6a0e-2c1f-4c8e-9a51-3f3c1d2e4b5a"}`),
		"extra field":  b64(`{"t":"2026-12-06T10:00:00Z","id":"0b9d6a0e-2c1f-4c8e-9a51-3f3c1d2e4b5a","x":1}`),
		"bad time":     b64(`{"t":"yesterday","id":"0b9d6a0e-2c1f-4c8e-9a51-3f3c1d2e4b5a"}`),
	} {
		if _, err := DecodeCursor(s); err == nil {
			t.Errorf("%s: tampered cursor accepted", name)
		}
	}
}

func TestNewListTrimsExtraRowAndSetsCursor(t *testing.T) {
	ids := []string{
		"00000000-0000-0000-0000-000000000003",
		"00000000-0000-0000-0000-000000000002",
		"00000000-0000-0000-0000-000000000001",
	}
	key := func(id string) Cursor { return Cursor{CreatedAt: time.Unix(1, 0).UTC(), ID: id} }

	page := NewList(ids, 2, key) // fetched limit+1 = 3 rows
	if len(page.Data) != 2 || page.Page.NextCursor == nil {
		t.Fatalf("got %d rows, next=%v", len(page.Data), page.Page.NextCursor)
	}
	c, _ := DecodeCursor(*page.Page.NextCursor)
	if c.ID != ids[1] {
		t.Errorf("cursor points at %s, want last returned row %s", c.ID, ids[1])
	}

	last := NewList(ids[:2], 2, key)
	if last.Page.NextCursor != nil {
		t.Error("last page must have next_cursor = null")
	}

	empty := NewList[string](nil, 10, key)
	if empty.Data == nil || len(empty.Data) != 0 {
		t.Error("empty page must be [] not null")
	}
}

func TestQueryPageLimits(t *testing.T) {
	for raw, wantErr := range map[string]bool{
		"":           false,
		"limit=1":    false,
		"limit=100":  false,
		"limit=0":    true,
		"limit=101":  true,
		"limit=1.5":  true,
		"limit=abc":  true,
		"cursor=zzz": true,
	} {
		q := NewQuery(httptest.NewRequest("GET", "/x?"+raw, nil))
		p := q.Page()
		if (q.Err() != nil) != wantErr {
			t.Errorf("%q: err=%v, wantErr=%v", raw, q.Err(), wantErr)
		}
		if raw == "" && p.Limit != DefaultLimit {
			t.Errorf("default limit = %d", p.Limit)
		}
	}
}

func TestQueryRejectsUnknownAndRepeatedParams(t *testing.T) {
	q := NewQuery(httptest.NewRequest("GET", "/x?stauts=QUEUED&bank_id=a&bank_id=b", nil))
	q.AllowOnly("status", "bank_id")
	q.UUID("bank_id")
	err := q.Err()
	e := wantAPIError(t, err, 400, "validation_failed")
	got := fmt.Sprint(e.Fields)
	if len(e.Fields) != 2 {
		t.Fatalf("fields = %s", got)
	}
}

func TestQueryEnumsAndTypes(t *testing.T) {
	q := NewQuery(httptest.NewRequest("GET", "/x?status=queued&status=HELD&status=PAID&p=7&t=2026-12-06T10:00:00Z&u=not-a-uuid", nil))
	got := q.Enums("status", []string{"QUEUED", "HELD"})
	if len(got) != 2 || got[0] != "QUEUED" || got[1] != "HELD" {
		t.Errorf("enums = %v", got)
	}
	if p := q.Int("p", 1, 5); p != nil {
		t.Errorf("out-of-range int accepted: %d", *p)
	}
	if tm := q.Time("t"); tm == nil || tm.Year() != 2026 {
		t.Errorf("time = %v", tm)
	}
	if u := q.UUID("u"); u != nil {
		t.Error("bad uuid accepted")
	}
	e := wantAPIError(t, q.Err(), 400, "validation_failed")
	if len(e.Fields) != 3 { // PAID, p range, u
		t.Errorf("fields = %+v", e.Fields)
	}
}
