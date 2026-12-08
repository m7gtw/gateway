package cachebackend

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testservices"
)

type fakeTransport struct {
	mu       sync.Mutex
	data     map[string][]byte
	fail     bool
	afterGet func(string)
}

func newFake() *fakeTransport { return &fakeTransport{data: map[string][]byte{}} }
func (f *fakeTransport) get(ctx context.Context, key string) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	f.mu.Lock()
	if f.fail {
		f.mu.Unlock()
		return nil, ErrUnavailable
	}
	v, ok := f.data[key]
	out := append([]byte(nil), v...)
	f.mu.Unlock()
	if f.afterGet != nil {
		f.afterGet(key)
	}
	if !ok {
		return nil, errMissing
	}
	return out, nil
}
func (f *fakeTransport) add(ctx context.Context, key string, value []byte) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.data[key]; ok {
		return false, nil
	}
	f.data[key] = append([]byte(nil), value...)
	return true, nil
}
func (f *fakeTransport) compare(ctx context.Context, key string, old, new []byte) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if string(f.data[key]) != string(old) {
		return false, nil
	}
	f.data[key] = append([]byte(nil), new...)
	return true, nil
}
func (f *fakeTransport) set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.data[key] = append([]byte(nil), value...)
	return nil
}
func (f *fakeTransport) ping(context.Context) error {
	if f.fail {
		return ErrUnavailable
	}
	return nil
}
func (f *fakeTransport) close() error { return nil }
func fixture(t *testing.T, slots int) (*Backend, *fakeTransport) {
	t.Helper()
	t.Setenv("BACKEND_TEST_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	// The Memcached constructor defers transport creation until an operation.
	// Install the fake first: a fake-only test must not start a real Redis
	// client or DNS goroutine, especially inside a synctest bubble.
	b, err := New(config.CacheBackendConfig{Backend: "memcached", Namespace: "bounded_test", KeyEnv: "BACKEND_TEST_KEY", Addresses: []string{"127.0.0.1:11211"}, AllowInsecure: true, MaxEntries: slots})
	if err != nil {
		t.Fatal(err)
	}
	if b.redis != nil {
		t.Fatal("fake fixture unexpectedly constructed a live transport")
	}
	fake := newFake()
	b.redis = fake
	return b, fake
}
func TestEncryptedSlotsGenerationPurgeCollisionAndTamper(t *testing.T) {
	b, f := fixture(t, 1)
	ctx := context.Background()
	identity := sha256.Sum256([]byte("config-v1"))
	token, err := b.Capture(ctx, identity)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("authorized-identity-payload"))
	value := Value{Body: []byte(`{"data":["private-content"]}`), ContentType: "application/json", Provider: "provider-one", Expires: time.Now().Add(time.Minute)}
	if err = b.Set(ctx, token, digest, value); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(f.data[b.slotKey(digest)]), "private-content") {
		t.Fatal("plaintext content persisted")
	}
	got, hit, err := b.Get(ctx, token, digest)
	if err != nil || !hit || string(got.Body) != string(value.Body) {
		t.Fatal("encrypted roundtrip failed", hit, err)
	}
	wrong := sha256.Sum256([]byte("other-identity"))
	if _, hit, err = b.Get(ctx, token, wrong); err != nil || hit {
		t.Fatal("slot collision leaked content")
	}
	if err = b.Purge(ctx, identity); err != nil {
		t.Fatal(err)
	}
	if err = b.Set(ctx, token, digest, value); err == nil {
		t.Fatal("old callback reported successful store")
	}
	if _, hit, _ = b.Get(ctx, token, digest); hit {
		t.Fatal("old callback resurrected purged content")
	}
	current, _ := b.Capture(ctx, identity)
	if current == token {
		t.Fatal("purge did not change generation")
	}
	_ = b.Set(ctx, current, digest, value)
	raw := f.data[b.slotKey(digest)]
	raw[len(raw)-1] ^= 1
	if _, hit, err = b.Get(ctx, current, digest); hit || err != nil {
		t.Fatal("tampered value used")
	}
	// A purge between slot read and the final generation check prevents a hit.
	_ = b.Set(ctx, current, digest, value)
	f.afterGet = func(key string) {
		if key == b.slotKey(digest) {
			f.mu.Lock()
			f.data[b.markerKey()] = []byte(tokenFor(identity))
			f.mu.Unlock()
		}
	}
	if _, hit, _ = b.Get(ctx, current, digest); hit {
		t.Fatal("purge during lookup returned old content")
	}
	f.afterGet = nil
	// Eviction of the generation marker creates a random generation, never reuses old slots.
	f.mu.Lock()
	delete(f.data, b.markerKey())
	f.mu.Unlock()
	recovered, _ := b.Capture(ctx, identity)
	if recovered == current {
		t.Fatal("evicted generation reused")
	}
	if _, hit, _ = b.Get(ctx, recovered, digest); hit {
		t.Fatal("marker eviction resurrected value")
	}
}

// A replica's boot check ran Capture with the identity it had before
// the control plane's overrides were applied, which replaced the shared
// generation marker, so every replica start discarded the fleet's entries
// (measured: a miss again after a restart, with the same configuration).
// Validate must keep a marker it did not write and create only a missing one.
func TestValidateKeepsTheSharedGeneration(t *testing.T) {
	b, f := fixture(t, 4)
	ctx := context.Background()
	serving := sha256.Sum256([]byte("identity the fleet serves under"))
	booting := sha256.Sum256([]byte("identity before the control overrides"))
	token, err := b.Capture(ctx, serving)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("entry"))
	value := Value{Body: []byte(`{"data":[]}`), ContentType: "application/json", Provider: "p", Expires: time.Now().Add(time.Minute)}
	if err = b.Set(ctx, token, digest, value); err != nil {
		t.Fatal(err)
	}
	if err = b.Validate(ctx, booting); err != nil {
		t.Fatal(err)
	}
	again, err := b.Capture(ctx, serving)
	if err != nil || again != token {
		t.Fatalf("boot check moved the shared generation: %v", err)
	}
	if _, hit, err := b.Get(ctx, again, digest); err != nil || !hit {
		t.Fatalf("entry lost after another replica's boot check: hit=%v err=%v", hit, err)
	}
	// An empty backend still gets its marker, so the CAS check has one to compare.
	fresh, freshData := fixture(t, 4)
	if err = fresh.Validate(ctx, booting); err != nil {
		t.Fatal(err)
	}
	if _, ok := freshData.data[fresh.markerKey()]; !ok {
		t.Fatal("boot check on an empty backend created no generation marker")
	}
	_ = f
}

func TestGenerationConfigRollbackExpirationBoundedConcurrencyAndErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, f := fixture(t, 3)
		ctx := context.Background()
		a := sha256.Sum256([]byte("a"))
		old, err := b.Capture(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		other := sha256.Sum256([]byte("b"))
		if _, err := b.Capture(ctx, other); err != nil {
			t.Fatal(err)
		}
		back, err := b.Capture(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		if old == back {
			t.Fatal("rollback restored generation")
		}
		digest := sha256.Sum256([]byte("digest"))
		value := Value{Body: []byte("body"), ContentType: "application/json", Provider: "p", Expires: time.Now().Add(15 * time.Millisecond)}
		if err := b.Set(ctx, back, digest, value); err != nil {
			t.Fatal("write expiry fixture:", err)
		}
		if got, hit, err := b.Get(ctx, back, digest); err != nil || !hit || string(got.Body) != "body" {
			t.Fatal("expiry fixture must hit before expiration", hit, err)
		}
		// Only the synctest clock advances; the verdict has no wall-clock sleep.
		time.Sleep(25 * time.Millisecond)
		if _, hit, err := b.Get(ctx, back, digest); err != nil || hit {
			t.Fatal("expired content returned", hit, err)
		}
		for i := 0; i < 100; i++ {
			d := sha256.Sum256([]byte(fmt.Sprint(i)))
			value.Expires = time.Now().Add(time.Minute)
			if err := b.Set(ctx, back, d, value); err != nil {
				t.Fatal(err)
			}
		}
		if len(f.data) > b.Capacity()+1 {
			t.Fatal("slot capacity exceeded")
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := b.Capture(canceled, a); !errors.Is(err, ErrUnavailable) {
			t.Fatal("cancellation ignored")
		}
		f.fail = true
		if err := b.Ping(ctx); !errors.Is(err, ErrUnavailable) {
			t.Fatal("error not sanitized")
		}
	})
}

// Real services are opt-in; gates set both env vars rather than silently claiming coverage.
func TestRealRedisAndMemcachedSharedBackend(t *testing.T) {
	for _, kind := range []string{"redis", "memcached"} {
		t.Run(kind, func(t *testing.T) {
			env, service := testservices.RedisURL, testservices.Redis
			if kind == "memcached" {
				env, service = testservices.MemcachedAddress, testservices.Memcached
			}
			endpoint := service(t)
			t.Setenv("BACKEND_INTEGRATION_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
			cfg := config.CacheBackendConfig{Backend: kind, Namespace: fmt.Sprintf("test_%s_%d", kind, time.Now().UnixNano()), KeyEnv: "BACKEND_INTEGRATION_KEY", Timeout: "1s", AllowInsecure: true, MaxEntries: 2}
			if kind == "redis" {
				cfg.URLEnv = env
			} else {
				cfg.Addresses = []string{endpoint}
			}
			one, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer one.Close()
			two, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer two.Close()
			ctx := context.Background()
			if err = one.Ping(ctx); err != nil {
				t.Fatal("real server ping", err)
			}
			identity := sha256.Sum256([]byte("config"))
			token, err := one.Capture(ctx, identity)
			if err != nil {
				t.Fatal(err)
			}
			other, err := two.Capture(ctx, identity)
			if err != nil || token != other {
				t.Fatal("replicas disagree", err)
			}
			digest := sha256.Sum256([]byte("credential-and-payload"))
			value := Value{Body: []byte(`{"data":[1]}`), ContentType: "application/json", Provider: "p", Expires: time.Now().Add(time.Second)}
			if err = one.Set(ctx, token, digest, value); err != nil {
				t.Fatal(err)
			}
			if got, hit, err := two.Get(ctx, other, digest); err != nil || !hit || string(got.Body) != string(value.Body) {
				t.Fatal("cross replica hit", hit, err)
			}
			if err = two.Purge(ctx, identity); err != nil {
				t.Fatal(err)
			}
			_ = one.Set(ctx, token, digest, value)
			if _, hit, err := two.Get(ctx, other, digest); err != nil || hit {
				t.Fatal("purge vs old writer", hit, err)
			}
			current, err := two.Capture(ctx, identity)
			if err != nil {
				t.Fatal("capture expiry fixture:", err)
			}
			value.Expires = time.Now().Add(5 * time.Minute)
			if err := one.Set(ctx, current, digest, value); err != nil {
				t.Fatal("write expiry fixture:", err)
			}
			if got, hit, err := two.Get(ctx, current, digest); err != nil || !hit || string(got.Body) != string(value.Body) {
				t.Fatal("real expiry fixture must first hit", hit, err)
			}
			// Observe the actual server TTL, then expire it explicitly instead of
			// making elapsed wall time a test condition. Logical expiry is checked
			// independently with a controlled clock above.
			expireRealFixtureSlot(t, ctx, one, one.slotKey(digest))
			if _, hit, err := two.Get(ctx, current, digest); err != nil || hit {
				t.Fatal("real server expiry", hit, err)
			}
			var wg sync.WaitGroup
			for i := 0; i < 16; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, e := one.Capture(ctx, identity)
					if e != nil {
						t.Errorf("concurrent generation: %v", e)
					}
				}()
			}
			wg.Wait()
		})
	}
}

// expireRealFixtureSlot uses only this test's isolated namespace and service.
// Redis PTTL and Memcached's meta t flag prove that a finite TTL was stored.
func expireRealFixtureSlot(t *testing.T, ctx context.Context, b *Backend, key string) {
	t.Helper()
	err := b.operation(ctx, func(ctx context.Context, raw transport) error {
		switch client := raw.(type) {
		case *redisTransport:
			ttl, err := client.client.PTTL(ctx, key).Result()
			if err != nil {
				return err
			}
			if ttl <= 0 || ttl > 5*time.Minute {
				return errors.New("Redis did not store a bounded TTL")
			}
			removed, err := client.client.PExpire(ctx, key, 0).Result()
			if err != nil {
				return err
			}
			if !removed {
				return errors.New("Redis expiry did not find the stored item")
			}
			return nil
		case *memcachedTransport:
			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", b.cfg.Addresses[0])
			if err != nil {
				return err
			}
			defer conn.Close()
			if deadline, ok := ctx.Deadline(); ok {
				if err := conn.SetDeadline(deadline); err != nil {
					return err
				}
			}
			if _, err := fmt.Fprintf(conn, "mg %s t\r\n", key); err != nil {
				return err
			}
			line, err := bufio.NewReader(io.LimitReader(conn, 128)).ReadString('\n')
			if err != nil {
				return err
			}
			fields := strings.Fields(line)
			if len(fields) != 2 || fields[0] != "HD" || !strings.HasPrefix(fields[1], "t") {
				return errors.New("Memcached did not return the stored TTL")
			}
			ttl, err := strconv.Atoi(strings.TrimPrefix(fields[1], "t"))
			// Set's ceiling (five minutes and one second) plus the second
			// the transport adds for Memcached's whole-second clock.
			if err != nil || ttl <= 0 || ttl > 302 {
				return errors.New("Memcached did not store a bounded TTL")
			}
			return client.client.Touch(key, -1)
		default:
			return errors.New("unsupported real expiry fixture")
		}
	})
	if err != nil {
		t.Fatal("controlled real server expiry:", err)
	}
}

func TestAdmissionBoundAndDeadlineDoNotCreateUnboundedWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, _ := fixture(t, 2)
		for i := 0; i < cap(b.slots); i++ {
			b.slots <- struct{}{}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		start := time.Now()
		if err := b.Ping(ctx); !errors.Is(err, ErrUnavailable) {
			t.Fatal("saturation not bounded")
		}
		if time.Since(start) > time.Second {
			t.Fatal("deadline ignored")
		}
		for i := 0; i < cap(b.slots); i++ {
			<-b.slots
		}
		if err := b.Ping(context.Background()); err != nil {
			t.Fatal("capacity was not released", err)
		}
	})
}

// The health check reports every step on real services and stops
// at the first failure on an unreachable one.
func TestProbeStepsOnRealServices(t *testing.T) {
	for _, kind := range []string{"redis", "memcached"} {
		t.Run(kind, func(t *testing.T) {
			env, service := testservices.RedisURL, testservices.Redis
			if kind == "memcached" {
				env, service = testservices.MemcachedAddress, testservices.Memcached
			}
			endpoint := service(t)
			t.Setenv("BACKEND_INTEGRATION_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
			cfg := config.CacheBackendConfig{Backend: kind, Namespace: fmt.Sprintf("probe_%s_%d", kind, time.Now().UnixNano()), KeyEnv: "BACKEND_INTEGRATION_KEY", Timeout: "1s", AllowInsecure: true, MaxEntries: 2}
			if kind == "redis" {
				cfg.URLEnv = env
			} else {
				cfg.Addresses = []string{endpoint}
			}
			b, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			steps := b.Probe(context.Background(), sha256.Sum256([]byte("config")))
			names := []string{}
			for _, s := range steps {
				if !s.OK {
					t.Fatalf("%s failed: %+v", s.Name, steps)
				}
				names = append(names, s.Name)
			}
			if strings.Join(names, ",") != "ping,generation,write,read,compare_and_swap" {
				t.Fatal(names)
			}
		})
	}
	t.Setenv("BACKEND_INTEGRATION_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	t.Setenv("BACKEND_DOWN_URL", "redis://127.0.0.1:1/0")
	down, err := New(config.CacheBackendConfig{Backend: "redis", Namespace: "probe_down", KeyEnv: "BACKEND_INTEGRATION_KEY", URLEnv: "BACKEND_DOWN_URL", Timeout: "200ms", AllowInsecure: true, MaxEntries: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer down.Close()
	if steps := down.Probe(context.Background(), sha256.Sum256([]byte("config"))); len(steps) != 1 || steps[0].Name != "ping" || steps[0].OK {
		t.Fatalf("%+v", steps)
	}
}

// memcachedClock reads the "time" of the server's stats: the whole-second
// clock its relative expirations count, so a test can tell when it ticks.
func memcachedClock(t *testing.T, conn net.Conn, reader *bufio.Reader) int64 {
	t.Helper()
	if _, err := io.WriteString(conn, "stats\r\n"); err != nil {
		t.Fatal(err)
	}
	clock := int64(-1)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal("memcached stats:", err)
		}
		line = strings.TrimSpace(line)
		if line == "END" {
			break
		}
		if value, ok := strings.CutPrefix(line, "STAT time "); ok {
			if clock, err = strconv.ParseInt(value, 10, 64); err != nil {
				t.Fatal("memcached stats time:", line)
			}
		}
	}
	if clock < 0 {
		t.Fatal("memcached stats carry no time")
	}
	return clock
}

// An entry written with a one-second TTL is still there right after the
// write. Memcached counts a relative expiration on its own whole-second
// clock, so an item stored with 1 was gone as soon as that clock ticked,
// which can be the next millisecond: the boot check (Validate) and the
// health check (Probe) write a one-second probe and read it back, and
// failed with "exact cache backend unavailable" whenever the tick fell
// between the two (the release gate's race round on a busy CI runner).
// The server's own clock is the oracle: the write lands within one second
// of it, the read comes after its next tick, and the entry still expires
// once the clock has passed the TTL and the extra second.
func TestMemcachedShortTTLOutlivesTheServerClockTick(t *testing.T) {
	address := testservices.Memcached(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(io.LimitReader(conn, 1<<20))
	tr, err := newMemcached(ctx, config.CacheBackendConfig{Backend: "memcached", Addresses: []string{address}, Timeout: "1s"})
	if err != nil {
		t.Fatal(err)
	}
	defer tr.close()
	key := fmt.Sprintf("ttl_tick_%d", time.Now().UnixNano())
	want := []byte("m7gtw-cache-probe-v1")
	// The write's second is known when the clock reads the same before
	// and after it.
	written := int64(-1)
	for attempt := 0; attempt < 5 && written < 0; attempt++ {
		before := memcachedClock(t, conn, reader)
		if err := tr.set(ctx, key, want, time.Second); err != nil {
			t.Fatal(err)
		}
		if memcachedClock(t, conn, reader) == before {
			written = before
		}
	}
	if written < 0 {
		t.Fatal("the memcached clock ticked across every one of five writes")
	}
	waitClock := func(at int64) {
		t.Helper()
		for memcachedClock(t, conn, reader) < at {
			select {
			case <-ctx.Done():
				t.Fatalf("the memcached clock never reached %d", at)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	waitClock(written + 1)
	if got, err := tr.get(ctx, key); err != nil || string(got) != string(want) {
		t.Fatalf("a one-second entry was gone after the server clock's next tick: %q %v", got, err)
	}
	waitClock(written + 2)
	if _, err := tr.get(ctx, key); !errors.Is(err, errMissing) {
		t.Fatalf("the entry outlived its TTL and the clock's second: %v", err)
	}
}
