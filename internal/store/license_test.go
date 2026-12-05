package store

import (
	"bytes"
	"errors"
	"testing"
)

func TestLicenseEncryptedOverrideVersionAuditAndRevertPostgres(t *testing.T) {
	s, ctx := inventoryTestStore(t)
	before := pendingMigrationHistory(t, ctx, s)
	if _, ok := before[96]; !ok {
		t.Fatal("schema96 missing")
	}
	snapshot, e := s.ControlSnapshot(ctx)
	if e != nil {
		t.Fatal(e)
	}
	cipher := []byte{0, 1, 2, 3, 255}
	v, e := s.SetLicense(WithAuditActor(ctx, "synthetic-license-admin"), &cipher, snapshot.Version, "license-set")
	if e != nil {
		t.Fatal(e)
	}
	got, e := s.ControlSnapshot(ctx)
	if e != nil || got.LicenseCiphertext == nil || !bytes.Equal(*got.LicenseCiphertext, cipher) {
		t.Fatal("encrypted override roundtrip")
	}
	if _, e = s.SetLicense(ctx, &cipher, snapshot.Version, "stale"); !errors.Is(e, ErrConflict) {
		t.Fatal("stale version accepted")
	}
	var actor, request string
	if e = s.pool.QueryRow(ctx, `SELECT actor,request_id FROM gateway_control_audit WHERE action='license.set' AND version=$1`, v).Scan(&actor, &request); e != nil || actor != "synthetic-license-admin" || request != "license-set" {
		t.Fatal("missing audit IDs")
	}
	if _, e = s.SetLicense(ctx, nil, v, "revert"); e != nil {
		t.Fatal(e)
	}
	got, e = s.ControlSnapshot(ctx)
	if e != nil || got.LicenseCiphertext != nil {
		t.Fatal("revert retained override")
	}
	after := pendingMigrationHistory(t, ctx, s)
	for id, stamp := range before {
		if after[id] != stamp {
			t.Fatal("license mutation rewrote migration history")
		}
	}
}
