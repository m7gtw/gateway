package gateway

import (
	"bytes"
	"context"
	"fmt"
	"strings"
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
