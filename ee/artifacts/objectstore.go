package artifacts

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/m7gtw/gateway/internal/cloudauth"
	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"
)

// The object store of artifacts.storage.location object_store: the same S3
// (SigV4), Google Cloud Storage and Azure Blob requests and credential
// sources as the log destinations (internal/cloudauth). The bucket stays
// private: the gateway writes, reads and deletes every object itself,
// after its own access check, and never hands out an object URL.
//
// Each write gets a name of its own (the page, its content hash and a
// random suffix), so a name is never reused while an older write of it
// could still be deleted. Before a write the name is recorded as pending
// in the database; the publish's transaction clears it, and records the
// object an update replaced or a delete left, which is deleted at once and
// otherwise by the sweep (sweepObjects): a failure leaves an orphan the
// settings report, never a page without its content.
//
// Every object is recorded with the store that holds it (id, a fingerprint
// of the bucket the configuration reaches, the same for every spelling of
// it). Reads go to the store configured now whatever store a page
// recorded, so a configuration that reaches the same bucket, or a bucket
// the objects were copied to, keeps every page readable. Deletes never
// cross stores: after artifacts.storage names another bucket, the objects
// recorded in the one before are never deleted from the one configured
// now, nor dropped, but stay pending and are reported as orphaned, for an
// operator to delete there or, once copied, to adopt (adoptObjects). An
// object recorded before stores were (store "") counts as the store
// configured now.

var errObjectStoreOff = errors.New("the page's content is in an object store this gateway no longer configures")

// The cloud credential sources are variables so tests can stand in.
var (
	awsCredentials = func(credential, region, profile string) cloudauth.AWSSource {
		return cloudauth.NewAWS(credential, region, profile, cloudauth.Env{})
	}
	googleTokens = func() cloudauth.TokenSource {
		return cloudauth.NewGoogle("https://www.googleapis.com/auth/devstorage.read_write", cloudauth.Env{})
	}
	azureTokens = func(credential string) cloudauth.TokenSource {
		return cloudauth.NewAzure(credential, "https://storage.azure.com/.default", cloudauth.Env{})
	}
)

type objectStore struct {
	cfg config.ArtifactObjectStore
	// fingerprint is id's value, computed once.
	fingerprint string
	client      *http.Client
	aws         cloudauth.AWSSource
	tokens      cloudauth.TokenSource
}

// objectStores keeps one client per storage block: the block is read at
// start, so a process holds one (a test process, one per block it tries).
var (
	objectStoresMu sync.Mutex
	objectStores   = map[config.ArtifactStorage]*objectStore{}
)

// objects is the object store artifacts.storage names in the YAML (it is
// read at start); nil with location database.
func (m *module) objects() *objectStore {
	storage := m.h.Base().Artifacts.Storage
	objectStoresMu.Lock()
	defer objectStoresMu.Unlock()
	o, ok := objectStores[storage]
	if !ok {
		o = newObjectStore(storage)
		objectStores[storage] = o
	}
	return o
}

func newObjectStore(s config.ArtifactStorage) *objectStore {
	if s.EffectiveLocation() != config.ArtifactStorageObjectStore {
		return nil
	}
	o := &objectStore{cfg: s.ObjectStore, fingerprint: storeFingerprint(s.ObjectStore),
		// timeout-policy:outbound one object store request; the tool call that waits for it has its own bound
		client: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	switch s.ObjectStore.Engine {
	case "s3":
		o.aws = awsCredentials(s.ObjectStore.Credential, s.ObjectStore.Region, s.ObjectStore.Profile)
	case "gcs":
		o.tokens = googleTokens()
	case "azure_blob":
		o.tokens = azureTokens(s.ObjectStore.Credential)
	}
	return o
}

// storeFingerprint names the bucket or container a configuration reaches,
// the same for every spelling of it: the engine; the endpoint or account
// URL normalized (scheme and host lower-cased, a default port and a
// trailing slash dropped); for S3, any AWS endpoint (none, the regional or
// dual-stack one, a VPC endpoint) as AWS itself, because a bucket's name
// is unique in its partition, and for Cloud Storage any googleapis.com
// endpoint as Google; then the bucket or container and, for S3, the
// region. Never a credential (a rotated credential reaches the same
// objects) nor the prefix (an object's name carries it).
func storeFingerprint(o config.ArtifactObjectStore) string {
	var parts []string
	switch o.Engine {
	case "s3":
		endpoint, host := normalEndpoint(o.Endpoint)
		switch {
		case endpoint == "" || host == "amazonaws.com" || strings.HasSuffix(host, ".amazonaws.com"):
			endpoint = "aws"
		case strings.HasSuffix(host, ".amazonaws.com.cn"):
			endpoint = "aws-cn"
		}
		// A region left out is the one an S3 client signs for by default.
		region := strings.ToLower(o.Region)
		if region == "" {
			region = s3DefaultRegion
		}
		parts = []string{"s3", endpoint, strings.ToLower(o.Bucket), region}
	case "gcs":
		endpoint, host := normalEndpoint(o.Endpoint)
		if endpoint == "" || host == "googleapis.com" || strings.HasSuffix(host, ".googleapis.com") {
			endpoint = "google"
		}
		parts = []string{"gcs", endpoint, strings.ToLower(o.Bucket)}
	default:
		account, _ := normalEndpoint(o.AccountURL)
		parts = []string{o.Engine, account, strings.ToLower(o.Container)}
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// s3DefaultRegion is the region of an S3 configuration that names none.
const s3DefaultRegion = "us-east-1"

// normalEndpoint is an endpoint URL in one spelling, with its host: scheme
// and host lower-cased, the scheme's default port and a trailing slash
// dropped. "" stays "".
func normalEndpoint(raw string) (string, string) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), "/"), ""
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	port := u.Port()
	if scheme == "https" && port == "443" || scheme == "http" && port == "80" {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host + strings.TrimSuffix(u.EscapedPath(), "/"), strings.ToLower(u.Hostname())
}

// id is the store's fingerprint, "" for none (location database).
func (o *objectStore) id() string {
	if o == nil {
		return ""
	}
	return o.fingerprint
}

// name is a new object's name: the prefix, the page, its content hash and
// a random suffix.
func (o *objectStore) name(id, digest string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	prefix := o.cfg.Prefix
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return prefix + "artifacts/" + id + "/" + digest + "-" + hex.EncodeToString(b[:])
}

// objectURL is where an object lives, for the engine.
func (o *objectStore) objectURL(name string) string {
	escaped := (&url.URL{Path: name}).EscapedPath()
	switch o.cfg.Engine {
	case "s3":
		if o.cfg.Endpoint != "" {
			// Path style, for S3-compatible stores.
			return strings.TrimSuffix(o.cfg.Endpoint, "/") + "/" + o.cfg.Bucket + "/" + escaped
		}
		return "https://" + o.cfg.Bucket + ".s3." + o.cfg.Region + ".amazonaws.com/" + escaped
	case "gcs":
		return o.gcsBase() + "/storage/v1/b/" + url.PathEscape(o.cfg.Bucket) + "/o/" + url.PathEscape(name)
	}
	return strings.TrimSuffix(o.cfg.AccountURL, "/") + "/" + url.PathEscape(o.cfg.Container) + "/" + escaped
}

func (o *objectStore) gcsBase() string {
	if o.cfg.Endpoint != "" {
		return strings.TrimSuffix(o.cfg.Endpoint, "/")
	}
	return "https://storage.googleapis.com"
}

// do sends one authenticated request and returns the status and up to
// limit bytes of the body.
func (o *objectStore) do(ctx context.Context, method, target string, body []byte, limit int64) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	if body == nil {
		req.Body, req.ContentLength = http.NoBody, 0
	}
	switch o.cfg.Engine {
	case "s3":
		creds, err := o.aws.Credentials(ctx)
		if err != nil {
			return 0, nil, fmt.Errorf("credential: %w", err)
		}
		if method == http.MethodPut {
			req.Header.Set("Content-Type", "text/plain; charset=utf-8")
		}
		cloudauth.SignS3(req, body, creds, o.cfg.Region, time.Now())
	default:
		token, err := o.tokens.Token(ctx)
		if err != nil {
			return 0, nil, fmt.Errorf("credential: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if o.cfg.Engine == "azure_blob" {
			req.Header.Set("x-ms-version", "2023-11-03")
			if method == http.MethodPut {
				req.Header.Set("x-ms-blob-type", "BlockBlob")
			}
		}
		if method == http.MethodPut || method == http.MethodPost {
			req.Header.Set("Content-Type", "text/plain; charset=utf-8")
		}
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if int64(len(raw)) > limit {
		return resp.StatusCode, nil, errors.New("object larger than its bound")
	}
	return resp.StatusCode, raw, nil
}

func (o *objectStore) put(ctx context.Context, name string, body []byte) error {
	method, target := http.MethodPut, o.objectURL(name)
	if o.cfg.Engine == "gcs" {
		q := url.Values{"uploadType": {"media"}, "name": {name}}
		method, target = http.MethodPost, o.gcsBase()+"/upload/storage/v1/b/"+url.PathEscape(o.cfg.Bucket)+"/o?"+q.Encode()
	}
	status, _, err := o.do(ctx, method, target, body, 64<<10)
	if err == nil && (status < 200 || status > 299) {
		err = fmt.Errorf("status %d", status)
	}
	return err
}

func (o *objectStore) get(ctx context.Context, name string, limit int) ([]byte, error) {
	target := o.objectURL(name)
	if o.cfg.Engine == "gcs" {
		target += "?alt=media"
	}
	status, raw, err := o.do(ctx, http.MethodGet, target, nil, int64(limit))
	if err == nil && status != http.StatusOK {
		err = fmt.Errorf("status %d", status)
	}
	return raw, err
}

// remove deletes an object; one already gone is deleted.
func (o *objectStore) remove(ctx context.Context, name string) error {
	status, _, err := o.do(ctx, http.MethodDelete, o.objectURL(name), nil, 64<<10)
	if err == nil && status != http.StatusNotFound && (status < 200 || status > 299) {
		err = fmt.Errorf("status %d", status)
	}
	return err
}

// objectErrorClass is a failure's fixed class for logs: never a URL, a
// bucket or a credential.
func objectErrorClass(err error) string {
	switch {
	case err == nil:
		return ""
	case strings.HasPrefix(err.Error(), "credential:"):
		return "credential"
	case strings.HasPrefix(err.Error(), "status "):
		return "rejected_" + strings.TrimPrefix(err.Error(), "status ")
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	return "transport"
}

// inStore reports whether an object recorded in store is in the one
// configured now (objects, nil for none): its own, or none recorded.
func inStore(objects *objectStore, store string) bool {
	return objects != nil && (store == "" || store == objects.id())
}

// deleteObject deletes an object the store recorded as pending and clears
// it; a failure is recorded on the pending row, for the sweep to retry and
// the settings to report. An object of another store than the one
// configured now (objects, nil for none) is left pending: it is orphaned.
// The result is the failure's class, "" when the object is gone (or a page
// holds it, and it was only forgotten), errOrphaned for another store's.
func (m *module) deleteObject(ctx context.Context, objects *objectStore, o store.ArtifactObject) (string, error) {
	_, cause, err := m.dropObject(ctx, objects, o, nil)
	return cause, err
}

// What dropObject did with a pending object: deleted it from the store,
// only forgot it because a page still holds it, or found its record already
// gone ("").
const (
	objectDeleted   = "deleted"
	objectForgotten = "forgotten"
)

// objectAudit names the operator who deletes a pending object.
type objectAudit struct{ actor, requestID string }

// dropObject is deleteObject with its outcome and, for an operator's
// deletion (by), its audit row: artifacts.object_deleted or
// artifacts.object_forgotten, written in the statement that clears the
// pending record, so neither is ever stored without the other.
func (m *module) dropObject(ctx context.Context, objects *objectStore, o store.ArtifactObject, by *objectAudit) (string, string, error) {
	if !inStore(objects, o.Store) {
		m.h.Log().WarnContext(ctx, "artifact_object_orphaned", "reason", "store_not_configured")
		return "", "", errOrphaned
	}
	name := o.Key
	db := m.h.Store()
	step, cancel := m.h.BackgroundStoreContext(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	held, err := db.ArtifactObjectReferenced(step, name)
	if err != nil {
		return "", "", err
	}
	outcome, cause := objectForgotten, ""
	if !held {
		outcome = objectDeleted
		if err := objects.remove(step, name); err != nil {
			cause = objectErrorClass(err)
			m.h.Log().WarnContext(ctx, "artifact_object_delete_failed", "error_class", cause)
		}
	}
	if by == nil || cause != "" {
		return outcome, cause, db.ResolveArtifactObject(step, name, cause)
	}
	cleared, err := db.ResolveArtifactObjectBy(store.WithAuditActor(step, by.actor), name, "artifacts.object_"+outcome, by.requestID)
	if err != nil || !cleared {
		outcome = ""
	}
	return outcome, "", err
}

// errOrphaned is an object of a store this gateway no longer configures.
var errOrphaned = errors.New("the object is in a store this gateway no longer configures")

// policyLoaded is how long ago this replica loaded the artifacts policy in
// force from its YAML (eehooks.ArtifactsHost.ArtifactsPolicyLoaded), nil
// when the settings hold the policy: every replica runs a stored policy,
// which became the newest as it was written.
func (m *module) policyLoaded(c *config.Config) *time.Duration {
	if c.Artifacts.Override() != nil {
		return nil
	}
	loaded := m.h.ArtifactsPolicyLoaded()
	return &loaded
}

// maintain is the module's background job, on every replica each minute:
// it reports the policy in force and, when that is the newest policy run
// (store.RevokeArtifactPublicLinks), revokes the public links it no longer
// allows (a YAML change applies here; one from the settings applied when it
// was written); it forgets the idempotency keys past their window, and
// sweeps the object store.
func (m *module) maintain(ctx context.Context) {
	c := m.h.Running()
	db := m.h.Store()
	if !c.Features[flag] || db == nil {
		return
	}
	step, cancel := m.h.BackgroundStoreContext(store.WithAuditActor(ctx, "system:artifacts-policy"), 5*time.Second)
	revoked, err := db.RevokeArtifactPublicLinks(step, c.Artifacts.Effective(), m.policyLoaded(c), "")
	cancel()
	switch {
	case err != nil:
		m.h.Log().WarnContext(ctx, "artifact_maintenance_failed", "step", "public_links", "error_class", "storage")
	case revoked > 0:
		m.h.Log().InfoContext(ctx, "artifact_public_links_revoked", "count", revoked, "reason", "policy")
	}
	step, cancel = m.h.BackgroundStoreContext(ctx, 5*time.Second)
	if _, err = db.ExpireArtifactPublishes(step, 1000); err != nil {
		m.h.Log().WarnContext(ctx, "artifact_maintenance_failed", "step", "idempotency_keys", "error_class", "storage")
	}
	cancel()
	m.sweepObjects(ctx)
}

// sweepObjects deletes, a batch at a time, the pending objects of the store
// configured now older than five minutes (a publish in flight finishes
// long before), and reports the objects still pending and the orphans.
func (m *module) sweepObjects(ctx context.Context) {
	db := m.h.Store()
	objects := m.objects()
	if objects != nil {
		step, cancel := m.h.BackgroundStoreContext(ctx, 5*time.Second)
		pending, err := db.PendingArtifactObjects(step, objects.id(), 5*time.Minute, 100)
		cancel()
		if err != nil {
			return
		}
		for _, p := range pending {
			if ctx.Err() != nil {
				return
			}
			_, _ = m.deleteObject(ctx, objects, store.ArtifactObject{Key: p.StorageKey, Store: p.Store})
		}
	}
	step, cancel := m.h.BackgroundStoreContext(ctx, 5*time.Second)
	defer cancel()
	if counts, err := db.ArtifactObjectsPending(step, objects.id()); err == nil {
		m.h.ArtifactObjects(counts.Pending, counts.Failed, counts.Orphaned)
	}
}
