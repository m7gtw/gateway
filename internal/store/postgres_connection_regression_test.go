//go:build unix

package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/m7gtw/gateway/internal/config"
	"github.com/m7gtw/gateway/internal/testservices"
)

func TestReviewPostgresCertificateFIFOIsBoundedBeforeStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "postgres-cert-fifo")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PG_REVIEW_CERT_FILE", path)
	done := make(chan error, 1)
	go func() {
		_, err := postgresSecretFile("PG_REVIEW_CERT_FILE")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("PostgreSQL certificate loader accepted a FIFO")
		}
	case <-time.After(200 * time.Millisecond):
		f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0600)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("blocked PostgreSQL certificate reader did not exit")
		}
		t.Fatal("PostgreSQL certificate open blocked outside startup deadline")
	}
}

// Authentication and admission share this pool. Exhaustion must deny every
// waiter promptly and must not poison later transactions after recovery.
func TestReviewPostgresConcurrentExhaustionAndRecovery(t *testing.T) {
	dsn := testservices.Database(t)
	zero := int32(0)
	// No admission reservation: the two ordinary acquisitions below take the
	// whole pool, as admission steps could.
	storage := config.Storage{Database: config.DatabaseConfig{MaxConns: 2, MinConns: &zero, AdmissionReservedConnections: &zero, AcquireTimeout: "30ms", MigrationTimeout: "30s", TLS: config.DatabaseTLS{Mode: "disable"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := OpenConfigured(ctx, dsn, storage)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.pool.Acquire(ctx)
	if err != nil {
		a.Release()
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	result := make(chan error, 24)
	for range cap(result) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			connection, err := s.pool.Acquire(ctx)
			if connection != nil {
				connection.Release()
			}
			result <- err
		}()
	}
	start := time.Now()
	wg.Wait()
	a.Release()
	b.Release()
	close(result)
	for err := range result {
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("exhausted admission failed to close: %v", err)
		}
	}
	if time.Since(start) > time.Second {
		t.Fatal("pool contention exceeded acquisition bound")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal("pool failed to recover", err)
	}
	defer tx.Rollback(context.Background())
	// Query duration exceeds acquisition duration; cancellation belongs only
	// to acquisition and must not leak into an already admitted transaction.
	if _, err := tx.Exec(ctx, "SELECT pg_sleep(0.06)"); err != nil {
		t.Fatal("acquisition deadline canceled a transaction", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
