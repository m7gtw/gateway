package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/store"

	"github.com/jackc/pgx/v5"
	"github.com/m7gtw/gateway/internal/corekit"
)

// Content-capture key rotation on PostgreSQL.

func rotationKey(t *testing.T, name, hexKey string) config.ContentKey {
	t.Helper()
	t.Setenv(name, hexKey)
	keys, err := config.ContentEncryptionKeys(config.Storage{ContentEncryptionKeyEnv: name})
	if err != nil || len(keys) != 1 {
		t.Fatal(keys, err)
	}
	return keys[0]
}

var rotationSeq atomic.Int64

// sealedCapture writes one record the way the capture path does, with
// writer's current key, and returns its id and plaintext.
func sealedCapture(t *testing.T, st *store.Store, writer []config.ContentKey, expired bool) (string, string) {
	t.Helper()
	id, plain, err := sealCapture(st, writer, expired)
	if err != nil {
		t.Fatal(err)
	}
	return id, plain
}

func sealCapture(st *store.Store, writer []config.ContentKey, expired bool) (string, string, error) {
	n := rotationSeq.Add(1)
	plain := fmt.Sprintf(`{"v":1,"request":{"body":"secret-%d"}}`, n)
	now := time.Now().UTC().Truncate(time.Microsecond)
	rec := store.ContentCapture{ID: "cc_" + corekit.RandomHex(16), RequestID: fmt.Sprintf("req-%d", n), TeamID: "team-a", KeyID: "key-a", Model: "m", Operation: "chat", Status: 200, Captured: "request", RequestBytes: len(plain), OccurredAt: now, ExpiresAt: now.Add(time.Hour)}
	if expired {
		rec.ExpiresAt = now.Add(-time.Minute)
	}
	rec.KeyRef = writer[0].Ref
	var err error
	if rec.WrappedKey, rec.Ciphertext, err = sealContent(writer[0], rec, []byte(plain)); err != nil {
		return "", "", err
	}
	return rec.ID, plain, st.InsertContentCapture(context.Background(), rec)
}

// allCaptures reads every record with its envelope, expired ones included.
func allCaptures(t *testing.T, conn *pgx.Conn) map[string]store.ContentCapture {
	t.Helper()
	rows, err := conn.Query(context.Background(), `SELECT `+"id,request_id,team_id,key_id,model,operation,status,captured,stream,request_bytes,response_bytes,request_truncated,response_truncated,output_blocked,key_ref,occurred_at,created_at,expires_at"+`,wrapped_key,ciphertext FROM gateway_content_captures`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]store.ContentCapture{}
	for rows.Next() {
		var c store.ContentCapture
		if err := rows.Scan(&c.ID, &c.RequestID, &c.TeamID, &c.KeyID, &c.Model, &c.Operation, &c.Status, &c.Captured, &c.Stream, &c.RequestBytes, &c.ResponseBytes, &c.RequestTruncated, &c.ResponseTruncated, &c.OutputBlocked, &c.KeyRef, &c.OccurredAt, &c.CreatedAt, &c.ExpiresAt, &c.WrappedKey, &c.Ciphertext); err != nil {
			t.Fatal(err)
		}
		out[c.ID] = c
	}
	return out
}

func rewrapOptions(apply bool, batch int) store.ContentRewrapOptions {
	return store.ContentRewrapOptions{BatchSize: batch, Apply: apply, RequestID: "req-" + corekit.RandomHex(4), LockTimeout: 5 * time.Second}
}

func rotationConn(t *testing.T, url string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

func rotationConfig(t *testing.T, current, previous string) *config.Config {
	return &config.Config{Features: map[string]bool{"content_key_rotation": true}, Storage: config.Storage{ContentEncryptionKeyEnv: current, ContentEncryptionPreviousKeyEnv: previous}}
}

func TestContentKeyRotationResumesAndRetiresPostgres(t *testing.T) {
	st, url := isolatedPostgresStore(t)
	conn := rotationConn(t, url)
	ctx := context.Background()
	oldKey := rotationKey(t, "ROTATION_OLD", strings.Repeat("1a", 32))
	newKey := rotationKey(t, "ROTATION_NEW", strings.Repeat("2b", 32))
	plain := map[string]string{}
	for i := 0; i < 25; i++ {
		id, p := sealedCapture(t, st, []config.ContentKey{oldKey}, i == 0)
		plain[id] = p
	}
	before := allCaptures(t, conn)
	rotating := []config.ContentKey{newKey, oldKey}

	// Removing the old key now is refused at boot; keeping it as previous is not.
	if err := CheckContentKeyRetirement(ctx, st, rotationConfig(t, "ROTATION_NEW", "")); err == nil || !strings.Contains(err.Error(), "content key retirement refused") {
		t.Fatal("old key removal accepted while records use it", err)
	}
	if err := CheckContentKeyRetirement(ctx, st, rotationConfig(t, "ROTATION_NEW", "ROTATION_OLD")); err != nil {
		t.Fatal(err)
	}
	off := rotationConfig(t, "ROTATION_NEW", "")
	off.Features["content_key_rotation"] = false
	if err := CheckContentKeyRetirement(ctx, st, off); err != nil {
		t.Fatal("flag off must keep the existing boot", err)
	}

	// A check writes nothing.
	check, err := st.RewrapContentCaptures(ctx, newKey.Ref, rewrapOptions(false, 5), ContentRewrapTransform(rotating))
	if err != nil || check.Pending != 25 || check.Rewrapped != 0 || check.AlreadyCurrent != 0 {
		t.Fatalf("check %+v %v", check, err)
	}

	// Interrupt the apply inside its third batch: two batches stay committed.
	cut, cancel := context.WithCancel(ctx)
	var seen atomic.Int64
	inner := ContentRewrapTransform(rotating)
	interrupted, err := st.RewrapContentCaptures(cut, newKey.Ref, rewrapOptions(true, 5), func(rec store.ContentCapture) ([]byte, error) {
		if seen.Add(1) == 12 {
			cancel()
		}
		return inner(rec)
	})
	cancel()
	if !errors.Is(err, context.Canceled) || interrupted.Rewrapped != 10 || interrupted.Batches != 2 {
		t.Fatalf("interrupted %+v %v", interrupted, err)
	}
	usage, _ := st.ContentKeyUsage(ctx)
	status := contentKeyStatus(rotating, usage)
	if status.CurrentRecords != 10 || status.PreviousRecords != 15 || status.Complete {
		t.Fatalf("partial status %+v", status)
	}
	var audits, audited int64
	if err := conn.QueryRow(ctx, `SELECT count(*),coalesce(sum(version),0) FROM gateway_control_audit WHERE action='content_key.rewrap'`).Scan(&audits, &audited); err != nil || audits != 2 || audited != 10 {
		t.Fatal("per-batch audit", audits, audited, err)
	}
	// Mid-rotation every record still opens with both keys configured.
	for id, c := range allCaptures(t, conn) {
		got, err := openContent(rotating, c)
		if err != nil || string(got) != plain[id] {
			t.Fatal("mid-rotation read", id, err)
		}
	}

	// Resume, then an idempotent rerun.
	resumed, err := st.RewrapContentCaptures(ctx, newKey.Ref, rewrapOptions(true, 5), ContentRewrapTransform(rotating))
	if err != nil || resumed.Rewrapped != 15 || resumed.AlreadyCurrent != 25 {
		t.Fatalf("resume %+v %v", resumed, err)
	}
	again, err := st.RewrapContentCaptures(ctx, newKey.Ref, rewrapOptions(true, 5), ContentRewrapTransform(rotating))
	if err != nil || again.Rewrapped != 0 || again.Scanned != 0 || again.AlreadyCurrent != 25 {
		t.Fatalf("rerun %+v %v", again, err)
	}

	// Only key_ref and wrapped_key changed; everything opens with the new key alone.
	after := allCaptures(t, conn)
	for id, c := range after {
		b := before[id]
		if !bytes.Equal(c.Ciphertext, b.Ciphertext) || c.ExpiresAt != b.ExpiresAt || c.RequestID != b.RequestID || bytes.Equal(c.WrappedKey, b.WrappedKey) || c.KeyRef != newKey.Ref {
			t.Fatal("rewrap changed more than the wrap", id)
		}
		got, err := openContent([]config.ContentKey{newKey}, c)
		if err != nil || string(got) != plain[id] {
			t.Fatal("new-key read", id, err)
		}
		if _, err := openContent([]config.ContentKey{oldKey}, c); err == nil {
			t.Fatal("old key still opens a rewrapped record")
		}
	}
	if len(after) != 25 {
		t.Fatal("records lost", len(after))
	}
	if err := CheckContentKeyRetirement(ctx, st, rotationConfig(t, "ROTATION_NEW", "")); err != nil {
		t.Fatal("retirement refused after completion", err)
	}
	// An expired record awaiting the purge is never revealed: it does not
	// hold a retired key back. A live one does.
	expiredID, _ := sealedCapture(t, st, []config.ContentKey{oldKey}, true)
	if err := CheckContentKeyRetirement(ctx, st, rotationConfig(t, "ROTATION_NEW", "")); err != nil {
		t.Fatal("expired record blocked retirement", err)
	}
	liveID, _ := sealedCapture(t, st, []config.ContentKey{oldKey}, false)
	if err := CheckContentKeyRetirement(ctx, st, rotationConfig(t, "ROTATION_NEW", "")); err == nil {
		t.Fatal("live record on a removed key accepted")
	}
	if _, err := conn.Exec(ctx, `DELETE FROM gateway_content_captures WHERE id=ANY($1)`, []string{expiredID, liveID}); err != nil {
		t.Fatal(err)
	}

	// Rollback before retirement: an operator who swaps the keys back rewraps
	// everything to the old key with the same command.
	back, err := st.RewrapContentCaptures(ctx, oldKey.Ref, rewrapOptions(true, 10), ContentRewrapTransform([]config.ContentKey{oldKey, newKey}))
	if err != nil || back.Rewrapped != 25 {
		t.Fatalf("rollback %+v %v", back, err)
	}
	for id, c := range allCaptures(t, conn) {
		if got, err := openContent([]config.ContentKey{oldKey}, c); err != nil || string(got) != plain[id] {
			t.Fatal("rollback read", id, err)
		}
	}
}

func TestContentKeyRotationBesideTwoReplicasPostgres(t *testing.T) {
	st, url := isolatedPostgresStore(t)
	conn := rotationConn(t, url)
	ctx := context.Background()
	oldKey := rotationKey(t, "ROTATION_OLD", strings.Repeat("3c", 32))
	newKey := rotationKey(t, "ROTATION_NEW", strings.Repeat("4d", 32))
	// Replica A already runs the target configuration; replica B is still on
	// the first rollout step (old current, new previous). Both read both keys.
	replicaA := []config.ContentKey{newKey, oldKey}
	replicaB := []config.ContentKey{oldKey, newKey}
	var mu sync.Mutex
	plain := map[string]string{}
	deleted := map[string]bool{}
	remember := func(id, p string) { mu.Lock(); plain[id] = p; mu.Unlock() }
	for i := 0; i < 40; i++ {
		remember(sealedCapture(t, st, replicaB, false))
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var failures atomic.Int64
	var failure atomic.Value
	fail := func(err error) { failures.Add(1); failure.Store(err.Error()) }
	for _, writer := range [][]config.ContentKey{replicaA, replicaB} {
		wg.Add(1)
		go func(keys []config.ContentKey) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				id, p, err := sealCapture(st, keys, false)
				if err != nil {
					fail(err)
					return
				}
				remember(id, p)
				time.Sleep(2 * time.Millisecond)
			}
		}(writer)
	}
	// Readers on both replicas reveal records through the audited store path.
	for _, reader := range [][]config.ContentKey{replicaA, replicaB} {
		wg.Add(1)
		go func(keys []config.ContentKey) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				mu.Lock()
				var id, want string
				for k, v := range plain {
					if !deleted[k] {
						id, want = k, v
						break
					}
				}
				mu.Unlock()
				rec, err := st.RevealContentCapture(store.WithAuditActor(ctx, "usr_reader"), store.ContentCaptureFilter{ID: id, All: true}, "reveal", func(string) string { return "test" })
				if errors.Is(err, store.ErrContentCaptureNotFound) {
					continue
				}
				if err != nil {
					fail(err)
					continue
				}
				got, err := openContent(keys, rec)
				if err != nil || string(got) != want {
					fail(fmt.Errorf("replica read %s: %v", id, err))
				}
			}
		}(reader)
	}
	// A deletion races the rewrap on a few records.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 5; i++ {
			mu.Lock()
			var id string
			for k := range plain {
				if !deleted[k] {
					id = k
					deleted[k] = true
					break
				}
			}
			mu.Unlock()
			if _, err := st.DeleteContentCaptures(store.WithAuditActor(ctx, "usr_admin"), store.ContentCaptureFilter{ID: id, All: true}, "delete"); err != nil {
				fail(err)
			}
			time.Sleep(15 * time.Millisecond)
		}
	}()
	// Two rewrap runs at once, repeatedly, while traffic continues.
	var rewrapped atomic.Int64
	var runs sync.WaitGroup
	for r := 0; r < 2; r++ {
		runs.Add(1)
		go func() {
			defer runs.Done()
			for i := 0; i < 4; i++ {
				res, err := st.RewrapContentCaptures(ctx, newKey.Ref, rewrapOptions(true, 7), ContentRewrapTransform(replicaA))
				if err != nil {
					fail(err)
					return
				}
				if res.UnknownKey != 0 || res.Unreadable != 0 {
					fail(fmt.Errorf("concurrent run left records %+v", res))
				}
				rewrapped.Add(res.Rewrapped)
				time.Sleep(10 * time.Millisecond)
			}
		}()
	}
	runs.Wait()
	close(stop)
	wg.Wait()
	if failures.Load() != 0 {
		t.Fatal(failures.Load(), failure.Load())
	}
	// Replica B is reconfigured; one final run finishes what B wrote meanwhile.
	final, err := st.RewrapContentCaptures(ctx, newKey.Ref, rewrapOptions(true, 7), ContentRewrapTransform(replicaA))
	if err != nil {
		t.Fatal(err)
	}
	rewrapped.Add(final.Rewrapped)
	usage, _ := st.ContentKeyUsage(ctx)
	if s := contentKeyStatus(replicaA, usage); !s.Complete {
		t.Fatalf("not complete %+v", s)
	}
	records := allCaptures(t, conn)
	mu.Lock()
	defer mu.Unlock()
	if len(records)+len(deleted) != len(plain) {
		t.Fatal("record count", len(records), len(deleted), len(plain))
	}
	var fromOld int64
	for id, want := range plain {
		c, ok := records[id]
		if deleted[id] {
			if ok {
				t.Fatal("deleted record came back", id)
			}
			continue
		}
		got, err := openContent([]config.ContentKey{newKey}, c)
		if !ok || err != nil || string(got) != want {
			t.Fatal("record lost or unreadable with the new key", id, err)
		}
	}
	if err := conn.QueryRow(ctx, `SELECT coalesce(sum(version),0) FROM gateway_control_audit WHERE action='content_key.rewrap'`).Scan(&fromOld); err != nil || fromOld != rewrapped.Load() || fromOld < 40-5 {
		t.Fatal("audited rewraps", fromOld, rewrapped.Load(), err)
	}
	if err := CheckContentKeyRetirement(ctx, st, rotationConfig(t, "ROTATION_NEW", "")); err != nil {
		t.Fatal(err)
	}
}

func TestContentKeyRotationWrongKeyFailsClosedPostgres(t *testing.T) {
	st, url := isolatedPostgresStore(t)
	conn := rotationConn(t, url)
	ctx := context.Background()
	oldKey := rotationKey(t, "ROTATION_OLD", strings.Repeat("5e", 32))
	newKey := rotationKey(t, "ROTATION_NEW", strings.Repeat("6f", 32))
	wrong := rotationKey(t, "ROTATION_WRONG", strings.Repeat("70", 32))
	plain := map[string]string{}
	for i := 0; i < 6; i++ {
		id, p := sealedCapture(t, st, []config.ContentKey{oldKey}, false)
		plain[id] = p
	}
	snapshot := func() string {
		var digest string
		if err := conn.QueryRow(ctx, `SELECT md5(string_agg(id||key_ref||encode(wrapped_key,'hex')||encode(ciphertext,'hex'),',' ORDER BY id)) FROM gateway_content_captures`).Scan(&digest); err != nil {
			t.Fatal(err)
		}
		return digest
	}
	original := snapshot()

	// A wrong previous key names a different reference: nothing is touched
	// and the boot is refused.
	res, err := st.RewrapContentCaptures(ctx, newKey.Ref, rewrapOptions(true, 4), ContentRewrapTransform([]config.ContentKey{newKey, wrong}))
	if err != nil || res.UnknownKey != 6 || res.Rewrapped != 0 || res.Pending != 0 {
		t.Fatalf("wrong previous %+v %v", res, err)
	}
	if snapshot() != original {
		t.Fatal("a wrong key changed stored records")
	}
	if err := CheckContentKeyRetirement(ctx, st, rotationConfig(t, "ROTATION_NEW", "ROTATION_WRONG")); err == nil {
		t.Fatal("boot accepted a wrong previous key")
	}
	// A key that claims the right reference but is not that key fails
	// authentication; still nothing is touched.
	impostor := config.ContentKey{Ref: oldKey.Ref, Key: wrong.Key}
	res, err = st.RewrapContentCaptures(ctx, newKey.Ref, rewrapOptions(true, 4), ContentRewrapTransform([]config.ContentKey{newKey, impostor}))
	if err != nil || res.Unreadable != 6 || res.Rewrapped != 0 {
		t.Fatalf("impostor %+v %v", res, err)
	}
	if snapshot() != original {
		t.Fatal("an unauthenticated key changed stored records")
	}

	// One altered record: the rest rotate, it stays exactly as it was and
	// keeps the old key required.
	var tampered string
	for id := range plain {
		tampered = id
		break
	}
	if _, err := conn.Exec(ctx, `UPDATE gateway_content_captures SET wrapped_key=set_byte(wrapped_key,20,get_byte(wrapped_key,20)#1) WHERE id=$1`, tampered); err != nil {
		t.Fatal(err)
	}
	altered := allCaptures(t, conn)[tampered]
	rotating := []config.ContentKey{newKey, oldKey}
	res, err = st.RewrapContentCaptures(ctx, newKey.Ref, rewrapOptions(true, 4), ContentRewrapTransform(rotating))
	if err != nil || res.Unreadable != 1 || res.Rewrapped != 5 {
		t.Fatalf("tampered %+v %v", res, err)
	}
	after := allCaptures(t, conn)
	if c := after[tampered]; c.KeyRef != oldKey.Ref || !bytes.Equal(c.WrappedKey, altered.WrappedKey) || !bytes.Equal(c.Ciphertext, altered.Ciphertext) {
		t.Fatal("unreadable record was rewritten")
	}
	if len(after) != 6 {
		t.Fatal("records lost", len(after))
	}
	usage, _ := st.ContentKeyUsage(ctx)
	if s := contentKeyStatus(rotating, usage); s.Complete || s.PreviousRecords != 1 || s.CurrentRecords != 5 {
		t.Fatalf("status %+v", s)
	}
	if err := CheckContentKeyRetirement(ctx, st, rotationConfig(t, "ROTATION_NEW", "")); err == nil {
		t.Fatal("retirement accepted while a record still names the old key")
	}
}

func TestContentKeyRotationStatusAPIPostgres(t *testing.T) {
	lab := newContentLab(t)
	c := lab.s.config.Load()
	t.Setenv("ROTATION_PREVIOUS", strings.Repeat("7a", 32))
	current := rotationKey(t, "CAPTURE_CONTENT_KEY", strings.Repeat("5a", 32))
	previous := rotationKey(t, "ROTATION_PREVIOUS", strings.Repeat("7a", 32))
	c.Storage.ContentEncryptionPreviousKeyEnv = "ROTATION_PREVIOUS"
	for i := 0; i < 3; i++ {
		sealedCapture(t, lab.s.store, []config.ContentKey{previous}, false)
	}
	sealedCapture(t, lab.s.store, []config.ContentKey{current}, false)
	read := func() map[string]any {
		w := lab.write("GET", "/api/admin/content-capture", "")
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		var body struct {
			Key map[string]any `json:"key"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return body.Key
	}
	if _, ok := read()["rotation"]; ok {
		t.Fatal("rotation status shown with the flag off")
	}
	c.Features["content_key_rotation"] = true
	rotation, _ := read()["rotation"].(map[string]any)
	if rotation["current_records"] != 1.0 || rotation["previous_records"] != 3.0 || rotation["unknown_records"] != 0.0 || rotation["complete"] != false {
		t.Fatal(rotation)
	}
	if strings.Contains(fmt.Sprint(rotation), strings.Repeat("7a", 32)) {
		t.Fatal("key material in status")
	}
}
