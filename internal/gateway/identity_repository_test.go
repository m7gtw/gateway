package gateway

import (
	"context"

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

type identityBlockingFixture struct {
	identityrepo.Repository
	reader *countingKeyReader
}

func (r *identityBlockingFixture) LookupManagedKey(ctx context.Context, digest []byte) (*config.Key, error) {
	return r.reader.LookupManagedKey(ctx, digest)
}
