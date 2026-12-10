package redis

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/boxgo/session"
	"github.com/vmihailenco/msgpack/v5"
)

// sessionWire 为 Redis 中 Session 的紧凑形态：短键 + 时间为 UTC Unix 秒，n 可选并保留四个时间的纳秒部分。
type sessionWire struct {
	I string            `json:"i" msgpack:"i"`
	U string            `json:"u" msgpack:"u"`
	P map[string]string `json:"p,omitempty" msgpack:"p,omitempty"`
	C int64             `json:"c" msgpack:"c"`
	M int64             `json:"m" msgpack:"m"`
	E int64             `json:"e" msgpack:"e"`
	D *int64            `json:"d,omitempty" msgpack:"d,omitempty"`
	N *[4]int32         `json:"n,omitempty" msgpack:"n,omitempty"`
}

func sessionToWire(s *session.Session) sessionWire {
	if s == nil {
		return sessionWire{}
	}
	w := sessionWire{
		I: s.ID,
		U: s.UserID,
		P: s.Payload,
		C: s.CreatedAt.Unix(),
		M: s.UpdatedAt.Unix(),
		E: s.ExpiresAt.Unix(),
	}
	if !s.DeletedAt.IsZero() {
		d := s.DeletedAt.Unix()
		w.D = &d
	}
	fractions := [4]int32{int32(s.CreatedAt.Nanosecond()), int32(s.UpdatedAt.Nanosecond()), int32(s.ExpiresAt.Nanosecond()), int32(s.DeletedAt.Nanosecond())}
	if fractions != [4]int32{} {
		w.N = &fractions
	}
	return w
}

func wireApplyToSession(s *session.Session, w sessionWire) error {
	var fractions [4]int32
	if w.N != nil {
		fractions = *w.N
		for _, n := range fractions {
			if n < 0 || n >= 1e9 {
				return fmt.Errorf("redis: invalid subsecond timestamp %d", n)
			}
		}
	}
	s.ID = w.I
	s.UserID = w.U
	s.Payload = w.P
	s.CreatedAt = time.Unix(w.C, int64(fractions[0])).UTC()
	s.UpdatedAt = time.Unix(w.M, int64(fractions[1])).UTC()
	s.ExpiresAt = time.Unix(w.E, int64(fractions[2])).UTC()
	if w.D != nil {
		s.DeletedAt = time.Unix(*w.D, int64(fractions[3])).UTC()
	} else {
		s.DeletedAt = time.Time{}
	}
	return nil
}

type jsonSession struct {
	Version int `json:"v"`
	sessionWire
}

func jsonSessionRecord(s *session.Session) jsonSession {
	return jsonSession{Version: 1, sessionWire: sessionToWire(s)}
}

func marshalSessionJSON(s *session.Session) ([]byte, error) {
	return json.Marshal(jsonSessionRecord(s))
}

func unmarshalSessionJSON(data []byte, s *session.Session) error {
	return decodeJSON(data, s, json.Unmarshal)
}

// Current writers put the format version first. Reordered versioned records
// still receive the same validation; unversioned records keep legacy coercions.
func decodeJSON(data []byte, s *session.Session, unmarshal func([]byte, interface{}) error) error {
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte(`{"v":`)) {
		var m map[string]interface{}
		if err := unmarshal(data, &m); err != nil {
			return err
		}
		if _, versioned := m["v"]; !versioned {
			return applyLooseSessionMap(s, m)
		}
	}

	// Pointers distinguish a missing timestamp from the Unix epoch.
	var record struct {
		Version int               `json:"v"`
		I       string            `json:"i"`
		U       string            `json:"u"`
		P       map[string]string `json:"p"`
		D       *int64            `json:"d"`
		C       *int64            `json:"c"`
		M       *int64            `json:"m"`
		E       *int64            `json:"e"`
		N       []int32           `json:"n"`
	}
	if err := unmarshal(data, &record); err != nil {
		return err
	}
	if record.Version != 1 {
		return fmt.Errorf("redis: unsupported JSON session version %d", record.Version)
	}
	if record.I == "" || record.U == "" || record.C == nil || record.M == nil || record.E == nil {
		return fmt.Errorf("redis: incomplete version 1 session")
	}
	// encoding/json accepts null as the zero value for string map entries and
	// array elements. Our writer omits optional fields and never emits null.
	if bytes.Contains(data, []byte("null")) {
		dec := json.NewDecoder(bytes.NewReader(data))
		for {
			token, err := dec.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			if token == nil {
				return fmt.Errorf("redis: unexpected null in version 1 session")
			}
		}
	}
	w := sessionWire{
		I: record.I, U: record.U, P: record.P,
		C: *record.C, M: *record.M, E: *record.E, D: record.D,
	}
	if record.N != nil {
		if len(record.N) != 4 {
			return fmt.Errorf("redis: expected four subsecond timestamp components")
		}
		w.N = (*[4]int32)(record.N)
	}
	return wireApplyToSession(s, w)
}

func marshalSessionMsgpack(s *session.Session) ([]byte, error) {
	return msgpack.Marshal(sessionToWire(s))
}

func unmarshalSessionMsgpack(data []byte, s *session.Session) error {
	var w sessionWire
	if err := msgpack.Unmarshal(data, &w); err != nil {
		return err
	}
	return wireApplyToSession(s, w)
}

func applyLooseSessionMap(s *session.Session, m map[string]interface{}) error {
	s.ID = pickStr(m, "i", "id")
	s.UserID = pickStr(m, "u", "userId")
	s.Payload = pickPayload(m)

	c, ok := pickTime(m, "c", "createdAt")
	if !ok {
		return fmt.Errorf("redis: session missing time field c/createdAt")
	}
	mu, ok := pickTime(m, "m", "updatedAt")
	if !ok {
		return fmt.Errorf("redis: session missing time field m/updatedAt")
	}
	e, ok := pickTime(m, "e", "expiresAt")
	if !ok {
		return fmt.Errorf("redis: session missing time field e/expiresAt")
	}
	s.CreatedAt = c
	s.UpdatedAt = mu
	s.ExpiresAt = e

	if t, ok := pickTime(m, "d", "deletedAt"); ok {
		s.DeletedAt = t
	} else {
		s.DeletedAt = time.Time{}
	}
	return nil
}

func pickStr(m map[string]interface{}, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if str, ok := v.(string); ok {
				return str
			}
		}
	}
	return ""
}

func pickPayload(m map[string]interface{}) map[string]string {
	for _, key := range []string{"p", "payload"} {
		raw, ok := m[key]
		if !ok {
			continue
		}
		switch v := raw.(type) {
		case map[string]interface{}:
			out := make(map[string]string, len(v))
			for k, val := range v {
				if str, ok := val.(string); ok {
					out[k] = str
				} else if val != nil {
					out[k] = fmt.Sprint(val)
				}
			}
			return out
		case map[string]string:
			return v
		}
	}
	return nil
}

func pickTime(m map[string]interface{}, keys ...string) (time.Time, bool) {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case float64:
			return time.Unix(int64(x), 0).UTC(), true
		case string:
			t, err := time.Parse(time.RFC3339Nano, x)
			if err != nil {
				t, err = time.Parse(time.RFC3339, x)
			}
			if err == nil {
				return t.UTC(), true
			}
		}
	}
	return time.Time{}, false
}
