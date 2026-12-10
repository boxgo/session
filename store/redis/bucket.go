package redis

import (
	"encoding/base64"
	"strconv"
	"strings"

	"github.com/boxgo/session"
	goredis "github.com/redis/go-redis/v9"
)

// The bucket count, hash and ID encoding are part of the persisted layout.
const bucketCount = 64

const bucketHex = "0123456789abcdef"

func bucketForUser(user string) int {
	hash := uint32(2166136261)
	for i := 0; i < len(user); i++ {
		hash = (hash ^ uint32(user[i])) * 16777619
	}
	return int(hash % bucketCount)
}

// FormatSessionID attaches the user's routing bucket to a library-generated
// 32-byte random token encoded with unpadded base64url.
func (s *RedisStore) FormatSessionID(userID, token string) string {
	bucket := bucketForUser(userID)
	return "s1." + string([]byte{bucketHex[bucket>>4], bucketHex[bucket&15]}) + "." + token
}

func bucketFromID(id string) (int, error) {
	const header = "s1."
	const tokenOffset = len(header) + 3
	if len(id) != tokenOffset+43 || !strings.HasPrefix(id, header) || id[tokenOffset-1] != '.' {
		return 0, session.ErrInvalidArgument
	}
	hi := strings.IndexByte(bucketHex, id[3])
	lo := strings.IndexByte(bucketHex, id[4])
	if hi < 0 || hi >= bucketCount/16 || lo < 0 {
		return 0, session.ErrInvalidArgument
	}
	var token [32]byte
	n, err := base64.RawURLEncoding.Strict().Decode(token[:], []byte(id[tokenOffset:]))
	if err != nil || n != len(token) {
		return 0, session.ErrInvalidArgument
	}
	return hi*16 + lo, nil
}

func hasHashTag(key string) bool {
	start := strings.IndexByte(key, '{')
	return start >= 0 && strings.IndexByte(key[start+1:], '}') > 0
}

func (s *RedisStore) initBuckets() {
	switch s.client.(type) {
	case *goredis.ClusterClient, *goredis.Ring:
	default:
		return
	}
	if hasHashTag(s.prefix) {
		return
	}
	// An empty or unmatched opening brace in the namespace would mask the
	// real hash tag. Escape '%' first to keep the encoding unambiguous.
	s.prefix = strings.NewReplacer("%", "%25", "{", "%7B").Replace(s.prefix)
	s.buckets = new([bucketCount]RedisStore)
	for i := range s.buckets {
		prefix := s.prefix + ":{session-bucket-" + strconv.Itoa(i) + "}"
		s.buckets[i] = RedisStore{client: s.client, prefix: prefix, codec: s.codec}
	}
}

func (s *RedisStore) forUser(user string) *RedisStore {
	if s.buckets == nil {
		return s
	}
	return &s.buckets[bucketForUser(user)]
}

func (s *RedisStore) forID(id string) (*RedisStore, error) {
	if id == "" {
		return nil, session.ErrInvalidArgument
	}
	if s.buckets == nil {
		return s, nil
	}
	i, err := bucketFromID(id)
	if err != nil {
		return nil, err
	}
	return &s.buckets[i], nil
}

// ValidateSessionID checks the backend's routing policy without Redis I/O.
func (s *RedisStore) ValidateSessionID(userID, id string) error {
	_, err := s.forOwner(userID, id)
	return err
}

func (s *RedisStore) forOwner(userID, id string) (*RedisStore, error) {
	if userID == "" {
		return nil, session.ErrInvalidArgument
	}
	bucket, err := s.forID(id)
	if err != nil || bucket != s.forUser(userID) {
		return nil, session.ErrInvalidArgument
	}
	return bucket, nil
}

func (s *RedisStore) userFromKey(key string) string {
	if s.buckets == nil {
		return strings.TrimPrefix(key, s.prefix+":user:")
	}
	_, user, ok := strings.Cut(strings.TrimPrefix(key, s.prefix+":"), "}:user:")
	if !ok || user == "" || s.forUser(user).userKey(user) != key {
		return ""
	}
	return user
}

func escapeGlob(s string) string {
	return strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[").Replace(s)
}
