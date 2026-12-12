package cachebackend

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// redisSemantic is the Redis side of the shared chat cache. It has its own
// client because its replies (a bucket list up to 1 MiB of up to 508
// elements) exceed the exact cache's frame bounds; it shares the backend's
// admission slots and per-operation deadline, so max_concurrency still
// bounds every remote operation of the process. Its pool opens no
// connection until the chat cache uses it.
type redisSemantic struct {
	backend *Backend
	client  *redis.Client
}

// A missing key takes its candidate; an empty candidate only reads, so the
// generation of a cache group is never created by a lookup.
var semanticGenerationsScript = redis.NewScript(`local ttl = tonumber(ARGV[#KEYS + 1])
local out = {}
for i, key in ipairs(KEYS) do
  local value = redis.call('GET', key)
  if not value then
    if ARGV[i] ~= '' then
      if ttl > 0 then redis.call('SET', key, ARGV[i], 'PX', ttl) else redis.call('SET', key, ARGV[i]) end
    end
    value = ARGV[i]
  end
  out[i] = value
end
return out`)

// semanticAppendScript keeps the newest ARGV[2] records and only ever
// lengthens the list's TTL, so a short-lived answer never expires the
// records of longer ones.
var semanticAppendScript = redis.NewScript(`redis.call('RPUSH', KEYS[1], ARGV[1])
redis.call('LTRIM', KEYS[1], -tonumber(ARGV[2]), -1)
local ttl = tonumber(ARGV[3])
if redis.call('PTTL', KEYS[1]) < ttl then redis.call('PEXPIRE', KEYS[1], ttl) end
return 1`)

// semanticError is ErrUnavailable for the chat cache, with the same fixed
// cause classes. unreadable marks a reply about one key (refused by the
// frame guard, or a key of another type) rather than about the server.
type semanticError struct {
	msg        string
	unreadable bool
}

func (e semanticError) Error() string { return e.msg }
func (e semanticError) Unwrap() error { return ErrUnavailable }
func (e semanticError) Is(target error) bool {
	return target == ErrSemanticUnreadable && e.unreadable
}

func (r *redisSemantic) run(ctx context.Context, stage string, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, r.backend.cfg.Duration())
	defer cancel()
	select {
	case r.backend.slots <- struct{}{}:
		defer func() { <-r.backend.slots }()
	case <-ctx.Done():
		return semanticError{msg: "semantic cache backend unavailable: waiting for a connection slot: " + causeClass(ctx.Err())}
	}
	if err := fn(ctx); err != nil {
		var reply redis.Error
		wrongType := errors.As(err, &reply) && strings.HasPrefix(reply.Error(), "WRONGTYPE")
		class := causeClass(err)
		if wrongType {
			class = "key holds another type"
		}
		return semanticError{msg: "semantic cache backend unavailable: redis " + stage + ": " + class, unreadable: wrongType || errors.Is(err, errReplyRejected)}
	}
	return nil
}

func millis(d time.Duration) string {
	ms := (d + time.Millisecond - 1) / time.Millisecond
	return strconv.FormatInt(int64(max(ms, 1)), 10)
}

func (r *redisSemantic) Generations(ctx context.Context, keys, candidates []string, ttl time.Duration) (out []string, err error) {
	err = r.run(ctx, "generation", func(ctx context.Context) error {
		args := make([]any, 0, len(candidates)+1)
		for _, c := range candidates {
			args = append(args, c)
		}
		if ttl > 0 {
			args = append(args, millis(ttl))
		} else {
			args = append(args, "0")
		}
		values, e := semanticGenerationsScript.Run(ctx, r.client, keys, args...).StringSlice()
		out = values
		return e
	})
	return
}

func (r *redisSemantic) Rotate(ctx context.Context, key, value string) error {
	return r.run(ctx, "purge", func(ctx context.Context) error { return r.client.Set(ctx, key, value, 0).Err() })
}

// bounded keeps a value only when it fits what this gateway writes: GETRANGE
// already stops a foreign oversized value at the bound plus one byte.
func bounded(v []byte) []byte {
	if len(v) == 0 || len(v) > semanticWireLimit {
		return nil
	}
	return v
}

func (r *redisSemantic) Get(ctx context.Context, key string) (value []byte, found bool, err error) {
	err = r.run(ctx, "read", func(ctx context.Context) error {
		v, e := r.client.GetRange(ctx, key, 0, semanticWireLimit).Bytes()
		if errors.Is(e, redis.Nil) {
			return nil
		}
		if e != nil {
			return e
		}
		value = bounded(v)
		found = value != nil
		return nil
	})
	return
}

func (r *redisSemantic) GetMany(ctx context.Context, keys []string) (values [][]byte, err error) {
	err = r.run(ctx, "read", func(ctx context.Context) error {
		pipe := r.client.Pipeline()
		cmds := make([]*redis.StringCmd, len(keys))
		for i, key := range keys {
			cmds[i] = pipe.GetRange(ctx, key, 0, semanticWireLimit)
		}
		if _, e := pipe.Exec(ctx); e != nil && !errors.Is(e, redis.Nil) {
			return e
		}
		values = make([][]byte, len(keys))
		for i, cmd := range cmds {
			v, e := cmd.Bytes()
			if e != nil && !errors.Is(e, redis.Nil) {
				return e
			}
			values[i] = bounded(v)
		}
		return nil
	})
	return
}

func (r *redisSemantic) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return r.run(ctx, "write", func(ctx context.Context) error { return r.client.Set(ctx, key, value, ttl).Err() })
}

func (r *redisSemantic) Append(ctx context.Context, key string, value []byte, keep int, ttl time.Duration) error {
	return r.run(ctx, "index", func(ctx context.Context) error {
		return semanticAppendScript.Run(ctx, r.client, []string{key}, value, strconv.Itoa(keep), millis(ttl)).Err()
	})
}

func (r *redisSemantic) List(ctx context.Context, key string) (out [][]byte, err error) {
	err = r.run(ctx, "index read", func(ctx context.Context) error {
		values, e := r.client.LRange(ctx, key, 0, -1).Result()
		if e != nil && !errors.Is(e, redis.Nil) {
			return e
		}
		out = make([][]byte, len(values))
		for i, v := range values {
			out[i] = []byte(v)
		}
		return nil
	})
	return
}
