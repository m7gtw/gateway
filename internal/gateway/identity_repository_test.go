package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/identityrepo"
)

type identityReaderFixture struct {
	identityrepo.Repository
	key   *config.Key
	err   error
	calls int
}

func (r *identityReaderFixture) LookupManagedKey(context.Context, []byte) (*config.Key, error) {
	r.calls++
	return r.key, r.err
}

func (r *identityReaderFixture) GetActiveConsoleUser(context.Context, string) (*identityrepo.ConsoleUser, error) {
	if r.err != nil {
		return nil, r.err
	}
	return &identityrepo.ConsoleUser{ID: "usr_selected", Role: "viewer", TeamIDs: []string{}, AdminTeamIDs: []string{}}, nil
}
func (r *identityReaderFixture) TeamEntitled(context.Context, config.PlanEntitlementsConfig, string, string) (bool, error) {
	return r.err == nil, r.err
}

func TestIdentityComponentSessionsAndPlansFailClosed(t *testing.T) {
	s, _ := adminFixture(t)
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["console_users"] = true })
	editLiveConfig(s, func(cfg *liveConfig) { cfg.Features["plan_entitlements"] = true })
	native := &identityReaderFixture{}
	s.SetIdentityRepository(native, 2)
	payload := fmt.Sprintf("%d.usr_selected.syntheticcsrf", time.Now().Add(time.Hour).Unix())
	request := httptest.NewRequest("GET", "/api/admin/session", nil)
	request.AddCookie(&http.Cookie{Name: adminCookie, Value: s.signSession(payload, s.config.Load())})
	if session, ok := s.readSession(request); !ok || session.Role != "viewer" || session.UserID != "usr_selected" {
		t.Fatal("selected native console identity not used")
	}
	native.err = identityrepo.ErrIdentityNotFound
	if _, ok := s.readSession(request); ok {
		t.Fatal("missing/disabled selected identity kept a live session")
	}
	native.err = errors.New("selected authority unavailable")
	if _, ok := s.readSession(request); ok {
		t.Fatal("unavailable selected identity kept a live session")
	}
	response := httptest.NewRecorder()
	if s.requireEntitlement(response, request, &config.Key{Team: "team_selected"}, "exact_cache") || response.Code != 503 {
		t.Fatal("unavailable selected plan did not fail closed")
	}
	native.err = nil
	response = httptest.NewRecorder()
	if !s.requireEntitlement(response, request, &config.Key{Team: "team_selected"}, "exact_cache") {
		t.Fatal("selected plan authority not consulted")
	}
}

func TestIdentityComponentSelectionDoesNotFallbackOnMissOrFailure(t *testing.T) {
	s, _ := adminFixture(t)
	baseline := &identityReaderFixture{key: &config.Key{ID: "baseline"}}
	native := &identityReaderFixture{key: &config.Key{ID: "selected"}}
	s.keyReader = baseline
	s.SetIdentityRepository(native, 2)
	digest := sha256.Sum256([]byte("synthetic-internal-identity-test"))
	request := httptest.NewRequest("GET", "/v1/models", nil)
	key, err := s.keyByDigest(request, digest[:])
	if err != nil || key == nil || key.ID != "selected" || baseline.calls != 0 {
		t.Fatalf("wrong identity component: key=%v error=%v", key, err)
	}
	native.key = nil
	key, err = s.keyByDigest(request, digest[:])
	if err != nil || key != nil || baseline.calls != 0 {
		t.Fatal("native miss fell through to another engine")
	}
	unavailable := errors.New("selected identity unavailable")
	s.forgetUnknownKeys()
	native.err = unavailable
	key, err = s.keyByDigest(request, digest[:])
	if key != nil || !errors.Is(err, unavailable) || baseline.calls != 0 {
		t.Fatal("native failure fell through or was hidden")
	}
	s.SetIdentityRepository(nil, 0)
	if s.identityRepository() != nil {
		t.Fatal("unset identity component became a typed-nil store")
	}
	key, err = s.keyByDigest(request, digest[:])
	if err != nil || key == nil || key.ID != "baseline" || baseline.calls != 1 {
		t.Fatal("legacy key reader was changed by internal selection")
	}
}

type identityBlockingFixture struct {
	identityrepo.Repository
	reader *countingKeyReader
}

func (r *identityBlockingFixture) LookupManagedKey(ctx context.Context, digest []byte) (*config.Key, error) {
	return r.reader.LookupManagedKey(ctx, digest)
}

func TestIdentityComponentPreservesLookupHeadroomAndResetGeneration(t *testing.T) {
	s, _ := adminFixture(t)
	native := &countingKeyReader{block: make(chan struct{}), entry: make(chan struct{}, 4)}
	s.SetIdentityRepository(&identityBlockingFixture{reader: native}, 2)
	if cap(s.identityKeys.slots) != 1 {
		t.Fatal("selected two-connection pool did not retain lookup headroom")
	}
	digest := digestOf("synthetic-selected-unknown-bearer")
	done := make(chan error, 1)
	go func() { _, err := s.keyByDigest(httptest.NewRequest("GET", "/v1/models", nil), digest); done <- err }()
	<-native.entry
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.keyByDigest(httptest.NewRequest("GET", "/v1/models", nil).WithContext(ctx), digestOf("another-unknown-selected-bearer")); !errors.Is(err, context.Canceled) {
		t.Fatal("saturated selected reader did not honor caller cancellation")
	}
	if native.calls.Load() != 1 {
		t.Fatal("saturated selected lookup acquired another connection")
	}
	// An in-flight miss cannot survive a key/owner mutation's generation reset.
	s.forgetUnknownKeys()
	close(native.block)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := s.keyByDigest(httptest.NewRequest("GET", "/v1/models", nil), digest); err != nil {
			t.Fatal(err)
		}
	}
	if native.calls.Load() != 2 {
		t.Fatal("selected reader lost reset-generation or repeated-miss caching")
	}
}
