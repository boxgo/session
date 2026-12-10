package redis_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/boxgo/session"
	sessredis "github.com/boxgo/session/store/redis"
	"github.com/vmihailenco/msgpack/v5"
)

func TestWireJSONRoundTrip(t *testing.T) {
	codec := sessredis.JSONCodec()
	now := time.Date(2026, 4, 9, 12, 0, 0, 123456789, time.UTC)
	del := now.Add(time.Hour)
	s := &session.Session{
		ID:        "sid",
		UserID:    "uid",
		Payload:   map[string]string{"k": "v"},
		CreatedAt: now,
		UpdatedAt: now,
		ExpiresAt: now.Add(30 * time.Minute),
		DeletedAt: del,
	}
	b, err := codec.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var got session.Session
	if err := codec.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != s.ID || got.UserID != s.UserID || got.Payload["k"] != "v" {
		t.Fatalf("meta mismatch: %+v", got)
	}
	if got.CreatedAt.Unix() != now.Unix() || got.UpdatedAt.Unix() != now.Unix() {
		t.Fatalf("time unix: got c=%v u=%v", got.CreatedAt, got.UpdatedAt)
	}
	if got.ExpiresAt.Unix() != s.ExpiresAt.Unix() || got.DeletedAt.Unix() != del.Unix() {
		t.Fatal("expires/deleted unix mismatch")
	}
}

func TestWireJSONLegacyRFC3339Keys(t *testing.T) {
	codec := sessredis.JSONCodec()
	raw := `{"id":"a","userId":"b","payload":{"x":"y"},"createdAt":"2026-04-09T10:00:00Z","updatedAt":"2026-04-09T10:00:00Z","expiresAt":"2026-04-09T11:00:00Z"}`
	var s session.Session
	if err := codec.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	if s.ID != "a" || s.UserID != "b" || s.Payload["x"] != "y" {
		t.Fatalf("got %+v", s)
	}
	if s.CreatedAt.IsZero() || s.ExpiresAt.IsZero() {
		t.Fatal("times not set")
	}
}

func TestWireSonicRoundTrip(t *testing.T) {
	codec := sessredis.SonicCodec()
	now := time.Unix(1712650800, 0).UTC()
	s := &session.Session{
		ID: "sid", UserID: "uid",
		Payload:   map[string]string{"k": "v"},
		CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Minute),
	}
	b, err := codec.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var got session.Session
	if err := codec.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != s.ID || got.Payload["k"] != "v" || got.ExpiresAt.Unix() != s.ExpiresAt.Unix() {
		t.Fatalf("got %+v", got)
	}
}

func TestWireMsgpackRoundTrip(t *testing.T) {
	codec := sessredis.MsgpackCodec()
	now := time.Unix(1712650800, 0).UTC()
	s := &session.Session{
		ID: "i", UserID: "u",
		CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Minute),
	}
	b, err := codec.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var got session.Session
	if err := codec.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != s.ID || got.ExpiresAt.Unix() != s.ExpiresAt.Unix() {
		t.Fatalf("got %+v", got)
	}
}

func TestSessionDefaultJSONNotCompact(t *testing.T) {
	s := &session.Session{ID: "x", UserID: "y", CreatedAt: time.Unix(1, 0).UTC(), UpdatedAt: time.Unix(2, 0).UTC(), ExpiresAt: time.Unix(3, 0).UTC()}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) == `null` {
		t.Fatal("unexpected null")
	}
	// 默认 JSON 使用 Session 定义的长字段名。
	var m map[string]interface{}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["id"] != s.ID || m["userId"] != s.UserID {
		t.Fatalf("expected default JSON fields id and userId, got keys %v", m)
	}
}

func TestWireMsgpackMatchesManual(t *testing.T) {
	s := &session.Session{ID: "a", UserID: "b", CreatedAt: time.Unix(10, 0).UTC(), UpdatedAt: time.Unix(11, 0).UTC(), ExpiresAt: time.Unix(12, 0).UTC()}
	c := sessredis.MsgpackCodec()
	cb, err := c.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	// 与 sessionWire 形态一致
	wb, err := msgpack.Marshal(struct {
		I string            `msgpack:"i"`
		U string            `msgpack:"u"`
		P map[string]string `msgpack:"p,omitempty"`
		C int64             `msgpack:"c"`
		M int64             `msgpack:"m"`
		E int64             `msgpack:"e"`
		D *int64            `msgpack:"d,omitempty"`
	}{I: "a", U: "b", C: 10, M: 11, E: 12})
	if err != nil {
		t.Fatal(err)
	}
	if string(cb) != string(wb) {
		t.Fatalf("msgpack bytes differ: codec=%q want=%q", cb, wb)
	}
}

func TestWireFractionalTimesAndLegacyReaders(t *testing.T) {
	base := time.Unix(1700000000, 0).UTC()
	want := session.Session{
		ID: "s", UserID: "u", CreatedAt: base.Add(time.Nanosecond), UpdatedAt: base.Add(125 * time.Millisecond),
		ExpiresAt: base.Add(500*time.Millisecond + time.Nanosecond), DeletedAt: base.Add(time.Second - time.Nanosecond),
	}
	type legacySeconds struct {
		C int64 `json:"c" msgpack:"c"`
		M int64 `json:"m" msgpack:"m"`
		E int64 `json:"e" msgpack:"e"`
		D int64 `json:"d" msgpack:"d"`
	}
	for _, c := range []sessredis.Codec{sessredis.JSONCodec(), sessredis.SonicCodec(), sessredis.MsgpackCodec()} {
		t.Run(c.Name(), func(t *testing.T) {
			data, err := c.Marshal(&want)
			if err != nil {
				t.Fatal(err)
			}
			var got session.Session
			if err := c.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if !got.CreatedAt.Equal(want.CreatedAt) || !got.UpdatedAt.Equal(want.UpdatedAt) || !got.ExpiresAt.Equal(want.ExpiresAt) || !got.DeletedAt.Equal(want.DeletedAt) {
				t.Fatalf("lost fractional time in %+v", got)
			}
			var old legacySeconds
			if c.Name() == "msgpack" {
				err = msgpack.Unmarshal(data, &old)
			} else {
				err = json.Unmarshal(data, &old)
			}
			if err != nil || old != (legacySeconds{base.Unix(), base.Unix(), base.Unix(), base.Unix()}) {
				t.Fatalf("legacy seconds = %+v, err = %v", old, err)
			}
		})
	}
}

func TestWireJSONRetainsLooseFields(t *testing.T) {
	// Short IDs, legacy aliases, non-string payload and zero Unix epoch were
	// accepted by the older JSON decoders, including with reordered keys.
	raw := []byte(`{"i":"a","u":"b","c":0,"m":1,"e":2,"payload":{"drop":null,"n":42},"deletedAt":"2026-04-09T10:00:00.123456789Z"}`)
	for _, c := range []sessredis.Codec{sessredis.JSONCodec(), sessredis.SonicCodec()} {
		var got session.Session
		if err := c.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.CreatedAt.Unix() != 0 || len(got.Payload) != 1 || got.Payload["n"] != "42" || got.DeletedAt.Nanosecond() != 123456789 {
			t.Fatalf("%s: unexpected session %+v", c.Name(), got)
		}
	}
}

func TestVersionedJSONValidatesFields(t *testing.T) {
	for _, c := range []sessredis.Codec{sessredis.JSONCodec(), sessredis.SonicCodec()} {
		t.Run(c.Name(), func(t *testing.T) {
			for _, raw := range []string{
				`{"v":2,"i":"s","u":"u","c":0,"m":0,"e":0}`,
				`{"v":1,"i":"s","u":"u","c":0,"m":0}`,
				`{"i":"s","u":"u","c":"2026-01-01T00:00:00Z","m":0,"e":0,"v":1}`,
				`{"v":1,"i":"s","u":"u","c":0,"m":0,"e":0,"n":[1,2]}`,
				`{"v":1,"i":"s","u":"u","c":0,"m":0,"e":0,"n":[0,0,0,1000000000]}`,
				`{"v":1,"i":"s","u":"u","c":0,"m":0,"e":0,"p":{"k":null}}`,
			} {
				var got session.Session
				if err := c.Unmarshal([]byte(raw), &got); err == nil {
					t.Errorf("accepted malformed record %s", raw)
				}
			}
			var got session.Session
			raw := []byte(`{"i":"s","u":"u","c":0,"m":0,"e":0,"p":{"k":"null"},"v":1}`)
			if err := c.Unmarshal(raw, &got); err != nil || got.Payload["k"] != "null" {
				t.Fatalf("valid reordered record: got %+v, err = %v", got, err)
			}
			data, err := c.Marshal(&got)
			if err != nil || !bytes.HasPrefix(data, []byte(`{"v":1,`)) {
				t.Fatalf("encoded version = %q, err = %v", data, err)
			}
			legacy := bytes.Replace(data, []byte(`"v":1,`), nil, 1)
			if len(data)-len(legacy) != 6 {
				t.Fatalf("unexpected byte overhead: %d", len(data)-len(legacy))
			}
			if err := c.Unmarshal(legacy, &got); err != nil || got.Payload["k"] != "null" {
				t.Fatalf("unversioned compact record: got %+v, err = %v", got, err)
			}
		})
	}
}
