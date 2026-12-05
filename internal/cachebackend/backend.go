// Package cachebackend implements bounded, encrypted exact-response storage.
// It does not authenticate callers: gateway authorization must precede every lookup.
package cachebackend

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/m7gtw/gateway/internal/config"
)

var ErrUnavailable = errors.New("exact cache backend unavailable")
var errMissing = errors.New("missing cache item")

type Value struct {
	Body                  []byte
	ContentType, Provider string
	Expires               time.Time
}
type Token string

type transport interface {
	get(context.Context, string) ([]byte, error)
	add(context.Context, string, []byte) (bool, error)
	compare(context.Context, string, []byte, []byte) (bool, error)
	set(context.Context, string, []byte, time.Duration) error
	ping(context.Context) error
	close() error
}

type Backend struct {
	cfg   config.CacheBackendConfig
	key   [32]byte
	box   cipher.AEAD
	redis transport
	slots chan struct{}
	// semantic is the shared chat cache, Redis only.
	semantic       *Semantic
	semanticClient *redisSemantic
}

func New(cfg config.CacheBackendConfig) (*Backend, error) {
	// Config validation is also required by callers; never expose third-party errors.
	raw := cfg.ContentKey()
	if len(raw) != 32 {
		return nil, fmt.Errorf("%w: content key must be 32 bytes", ErrUnavailable)
	}
	derive := func(label string) []byte {
		h := hmac.New(sha256.New, raw)
		_, _ = h.Write([]byte(label))
		return h.Sum(nil)
	}
	block, err := aes.NewCipher(derive("m7gtw/exact-cache/value/v1"))
	if err != nil {
		return nil, ErrUnavailable
	}
	box, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrUnavailable
	}
	b := &Backend{cfg: cfg, box: box, slots: make(chan struct{}, cfg.ConcurrencyLimit())}
	copy(b.key[:], derive("m7gtw/exact-cache/hmac/v1"))
	if cfg.Kind() == "redis" {
		b.redis, err = newRedis(cfg)
		if err != nil {
			return nil, unavailable("redis client configuration", err)
		}
		client, err := newRedisClient(cfg, semanticWireLimit+1024, semanticListMax)
		if err != nil {
			_ = b.redis.close()
			return nil, unavailable("redis client configuration", err)
		}
		b.semanticClient = &redisSemantic{backend: b, client: client}
		if b.semantic, err = NewSemantic(b.semanticClient, cfg.Namespace, raw, nil); err != nil {
			_ = b.Close()
			return nil, err
		}
	}
	if cfg.Kind() != "redis" && cfg.Kind() != "memcached" {
		return nil, fmt.Errorf("%w: unsupported backend kind", ErrUnavailable)
	}
	return b, nil
}

// Secret derives the gateway's request/snapshot HMAC; only a copy is returned.
func (b *Backend) Secret() [32]byte { return b.key }
func (b *Backend) Kind() string     { return b.cfg.Kind() }
func (b *Backend) Capacity() int    { return b.cfg.SlotLimit() }

// Semantic is the shared chat cache on this backend, or nil when the
// backend cannot hold it (Memcached).
func (b *Backend) Semantic() *Semantic { return b.semantic }

func (b *Backend) Close() error {
	var err error
	if b.semanticClient != nil {
		err = b.semanticClient.client.Close()
	}
	if b.redis != nil {
		err = errors.Join(b.redis.close(), err)
	}
	return err
}

func (b *Backend) operation(ctx context.Context, fn func(context.Context, transport) error) error {
	ctx, cancel := context.WithTimeout(ctx, b.cfg.Duration())
	defer cancel()
	select {
	case b.slots <- struct{}{}:
		defer func() { <-b.slots }()
	case <-ctx.Done():
		return unavailable("waiting for a connection slot", ctx.Err())
	}
	if ctx.Err() != nil {
		return unavailable("waiting for a connection slot", ctx.Err())
	}
	t := b.redis
	if t == nil {
		var err error
		t, err = newMemcached(ctx, b.cfg)
		if err != nil {
			return unavailable("memcached client configuration", err)
		}
		defer t.close()
	}
	if err := fn(ctx, t); err != nil {
		return unavailable(b.cfg.Kind()+" operation", err)
	}
	return nil
}

func (b *Backend) Ping(ctx context.Context) error {
	return b.operation(ctx, func(ctx context.Context, t transport) error { return t.ping(ctx) })
}

// Validate checks connection and the specific read/write/CAS primitives, using one
// shared synthetic probe that expires in one second, without purging live entries.
func (b *Backend) Validate(ctx context.Context, identity [32]byte) error {
	if err := b.Ping(ctx); err != nil {
		return err
	}
	// The boot check never moves the shared generation. A booting
	// replica computes its identity before the control plane's overrides are
	// applied, so it can differ from the one its running peers serve under;
	// replacing the marker would discard every entry the fleet holds at each
	// replica start (rollout, scale-up, node loss). The marker is created
	// only when there is none; the first lookup then captures the generation
	// with the identity the replica actually serves.
	if err := b.operation(ctx, func(ctx context.Context, t transport) error {
		_, err := t.get(ctx, b.markerKey())
		if !errors.Is(err, errMissing) {
			return err
		}
		candidate := tokenFor(identity)
		if candidate == "" {
			return ErrUnavailable
		}
		// Losing the race to another replica's marker is fine: it is kept.
		_, err = t.add(ctx, b.markerKey(), []byte(candidate))
		return err
	}); err != nil {
		return err
	}
	return b.operation(ctx, func(ctx context.Context, t transport) error {
		key := b.cfg.Namespace + ":probe"
		expected := []byte("m7gtw-cache-probe-v1")
		if err := t.set(ctx, key, expected, time.Second); err != nil {
			return err
		}
		got, err := t.get(ctx, key)
		if err != nil || !hmac.Equal(got, expected) {
			return ErrUnavailable
		}
		marker, err := t.get(ctx, b.markerKey())
		if err != nil {
			return err
		}
		_, err = t.compare(ctx, b.markerKey(), marker, marker)
		return err
	})
}

// ProbeStep is one timed step of a health check.
type ProbeStep struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
	// LatencyMS keeps two decimals: a local service answers well under 1 ms.
	LatencyMS float64 `json:"latency_ms"`
}

// Probe runs the health check step by step, so an operator sees which
// primitive fails and how slow each one is: ping, then a one-second probe
// key written, read back and compared, and the generation marker's CAS. It
// never purges or touches live entries.
func (b *Backend) Probe(ctx context.Context, identity [32]byte) []ProbeStep {
	steps := []ProbeStep{}
	run := func(name string, fn func() error) bool {
		start := time.Now()
		err := fn()
		steps = append(steps, ProbeStep{Name: name, OK: err == nil, LatencyMS: ProbeMS(time.Since(start))})
		return err == nil
	}
	key := b.cfg.Namespace + ":probe"
	expected := []byte("m7gtw-cache-probe-v1")
	if !run("ping", func() error { return b.Ping(ctx) }) {
		return steps
	}
	if !run("generation", func() error { _, err := b.Capture(ctx, identity); return err }) {
		return steps
	}
	if !run("write", func() error {
		return b.operation(ctx, func(ctx context.Context, t transport) error { return t.set(ctx, key, expected, time.Second) })
	}) {
		return steps
	}
	if !run("read", func() error {
		return b.operation(ctx, func(ctx context.Context, t transport) error {
			got, err := t.get(ctx, key)
			if err == nil && !hmac.Equal(got, expected) {
				return ErrUnavailable
			}
			return err
		})
	}) {
		return steps
	}
	run("compare_and_swap", func() error {
		return b.operation(ctx, func(ctx context.Context, t transport) error {
			marker, err := t.get(ctx, b.markerKey())
			if err != nil {
				return err
			}
			_, err = t.compare(ctx, b.markerKey(), marker, marker)
			return err
		})
	})
	return steps
}

// ProbeMS is a duration in milliseconds with two decimals.
func ProbeMS(d time.Duration) float64 { return math.Round(float64(d.Microseconds())/10) / 100 }

func (b *Backend) markerKey() string { return b.cfg.Namespace + ":epoch" }
func tokenFor(identity [32]byte) Token {
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return ""
	}
	return Token(hex.EncodeToString(identity[:]) + ":" + hex.EncodeToString(nonce[:]))
}
func validToken(token Token, identity [32]byte) bool {
	s := string(token)
	if len(s) != 129 || !strings.HasPrefix(s, hex.EncodeToString(identity[:])+":") {
		return false
	}
	_, err := hex.DecodeString(s[65:])
	return err == nil
}

func (b *Backend) generation(ctx context.Context, t transport, identity [32]byte, force bool) (Token, error) {
	candidate := tokenFor(identity)
	if candidate == "" {
		return "", ErrUnavailable
	}
	for attempt := 0; attempt < 8; attempt++ {
		old, err := t.get(ctx, b.markerKey())
		if errors.Is(err, errMissing) {
			ok, err := t.add(ctx, b.markerKey(), []byte(candidate))
			if err != nil {
				return "", err
			}
			if ok {
				return candidate, nil
			}
			continue
		}
		if err != nil {
			return "", err
		}
		if !force && validToken(Token(old), identity) {
			return Token(old), nil
		}
		ok, err := t.compare(ctx, b.markerKey(), old, []byte(candidate))
		if err != nil {
			return "", err
		}
		if ok {
			return candidate, nil
		}
	}
	return "", ErrUnavailable
}
func (b *Backend) Capture(ctx context.Context, identity [32]byte) (token Token, err error) {
	err = b.operation(ctx, func(ctx context.Context, t transport) error {
		var e error
		token, e = b.generation(ctx, t, identity, false)
		return e
	})
	return
}
func (b *Backend) Purge(ctx context.Context, identity [32]byte) error {
	return b.operation(ctx, func(ctx context.Context, t transport) error {
		_, err := b.generation(ctx, t, identity, true)
		return err
	})
}
func (b *Backend) slotKey(digest [32]byte) string {
	return b.cfg.Namespace + ":slot:" + strconv.FormatUint(binary.BigEndian.Uint64(digest[:8])%uint64(b.Capacity()), 10) // #nosec G115 -- modulo of a hash by the slot count; only selects a slot
}
func (b *Backend) current(ctx context.Context, t transport, token Token) bool {
	v, e := t.get(ctx, b.markerKey())
	return e == nil && hmac.Equal(v, []byte(token))
}

func (b *Backend) Get(ctx context.Context, token Token, digest [32]byte) (value Value, hit bool, err error) {
	err = b.operation(ctx, func(ctx context.Context, t transport) error {
		data, e := t.get(ctx, b.slotKey(digest))
		if errors.Is(e, errMissing) {
			return nil
		}
		if e != nil {
			return e
		}
		if len(data) > b.cfg.BodyLimit()+1024 || len(data) < b.box.NonceSize()+b.box.Overhead() {
			return nil
		}
		plain, e := b.box.Open(nil, data[:b.box.NonceSize()], data[b.box.NonceSize():], []byte(b.slotKey(digest)))
		if e != nil {
			return nil
		}
		decoded, ok := decode(plain, token, digest, b.cfg.BodyLimit())
		if !ok || !time.Now().Before(decoded.Expires) {
			return nil
		}
		// A purge/config change during lookup cannot serve the previous generation.
		if !b.current(ctx, t, token) || ctx.Err() != nil {
			return nil
		}
		value, hit = decoded, true
		return nil
	})
	return
}
func (b *Backend) Set(ctx context.Context, token Token, digest [32]byte, value Value) error {
	if len(value.Body) > b.cfg.BodyLimit() || len(value.ContentType) > 128 || len(value.Provider) > 128 || value.Expires.Before(time.Now()) || value.Expires.After(time.Now().Add(5*time.Minute+time.Second)) {
		return ErrUnavailable
	}
	return b.operation(ctx, func(ctx context.Context, t transport) error {
		if !b.current(ctx, t, token) {
			return ErrUnavailable
		}
		plain := encode(token, digest, value)
		nonce := make([]byte, b.box.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			return err
		}
		data := b.box.Seal(nonce, nonce, plain, []byte(b.slotKey(digest)))
		if len(data) > b.cfg.BodyLimit()+1024 {
			return ErrUnavailable
		}
		// A late writer may replace a newer slot (miss), but cannot resurrect its old epoch.
		return t.set(ctx, b.slotKey(digest), data, time.Until(value.Expires))
	})
}
func encode(token Token, digest [32]byte, v Value) []byte {
	data := []byte{1}
	data = append(data, digest[:]...)
	data = appendString(data, string(token))
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], uint64(v.Expires.UnixNano()))
	data = append(data, n[:]...)
	data = appendString(data, v.ContentType)
	data = appendString(data, v.Provider)
	return append(data, v.Body...)
}
func appendString(data []byte, v string) []byte {
	var n [2]byte
	binary.BigEndian.PutUint16(n[:], uint16(len(v))) // #nosec G115 -- Set refuses content type and provider over 128 bytes before encode
	data = append(data, n[:]...)
	return append(data, []byte(v)...)
}
func decode(data []byte, token Token, digest [32]byte, maxBody int) (Value, bool) {
	var v Value
	if len(data) < 33 || data[0] != 1 || !hmac.Equal(data[1:33], digest[:]) {
		return v, false
	}
	r := strings.NewReader(string(data[33:]))
	readString := func(limit int) (string, error) {
		var n [2]byte
		if _, e := io.ReadFull(r, n[:]); e != nil {
			return "", e
		}
		size := int(binary.BigEndian.Uint16(n[:]))
		if size > limit {
			return "", ErrUnavailable
		}
		p := make([]byte, size)
		_, e := io.ReadFull(r, p)
		return string(p), e
	}
	generation, e := readString(129)
	if e != nil || !hmac.Equal([]byte(generation), []byte(token)) {
		return v, false
	}
	var expiry [8]byte
	if _, e = io.ReadFull(r, expiry[:]); e != nil {
		return v, false
	}
	v.Expires = time.Unix(0, int64(binary.BigEndian.Uint64(expiry[:]))) // #nosec G115 -- expiry this gateway wrote, bounded to minutes; an overflow only reads as expired
	v.ContentType, e = readString(128)
	if e != nil {
		return v, false
	}
	v.Provider, e = readString(128)
	if e != nil {
		return v, false
	}
	if r.Len() > maxBody {
		return v, false
	}
	v.Body = make([]byte, r.Len())
	_, e = io.ReadFull(r, v.Body)
	return v, e == nil
}
