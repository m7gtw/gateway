package store

import (
	"context"
	"net/url"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/m7gtw/gateway/internal/config"
)

func TestPostgresBootSelectedStartupParameters(t *testing.T) {
	for _, tc := range []struct {
		query, source string
		known         bool
		value         time.Duration
	}{
		{"", "policy", true, time.Millisecond},
		{"statement_timeout=60000", "connection", true, time.Minute},
		{"statement_timeout=0", "connection", true, 0},
		{"statement_timeout=86400000", "connection", true, 24 * time.Hour},
		{"statement_timeout=1s", "", false, 0},
		{"statement_timeout=86400001", "", false, 0},
		{"statement_timeout=060000", "", false, 0},
	} {
		settings, err := postgresPoolConfig("postgres://synthetic:private-canary@127.0.0.1:1/unused?sslmode=disable&"+tc.query, config.Storage{Database: config.DatabaseConfig{StatementTimeout: "1.5ms"}})
		if err != nil {
			t.Fatal("controlled connection configuration rejected")
		}
		tracer := settings.ConnConfig.Tracer.(*acquireDeadlineTracer)
		selected := tracer.boot.values.SessionDefaults[0]
		if (selected.Source != "") != tc.known || selected.Source != tc.source || selected.Value != tc.value || tracer.boot.values.StatementTimeout != 1500*time.Microsecond || tracer.boot.migrated {
			t.Fatal("typed policy/selected startup precedence or precision changed")
		}
		if tc.query == "statement_timeout=1s" && settings.ConnConfig.RuntimeParams["statement_timeout"] != "1s" {
			t.Fatal("opaque valid value was rewritten")
		}
		if tc.query == "" && settings.ConnConfig.RuntimeParams["statement_timeout"] != "1" {
			t.Fatal("existing fractional millisecond truncation changed")
		}
	}
	for _, s := range []*Store{nil, {}} {
		if _, known := s.PoolSettingsObservation(); known {
			t.Fatal("unopened store invented settings")
		}
	}
}

func TestPostgresBootRealPoolSessionAndConcurrentObservation(t *testing.T) {
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires owned isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, tc := range []struct {
		name, input string
		wantMS      int64
		known       bool
		source      string
	}{
		{"policy", "", 60000, true, "policy"},
		{"equaldefault", "60000", 60000, true, "connection"},
		{"zero", "0", 0, true, "connection"},
		{"opaque", "1s", 1000, false, ""},
		{"outside", "86400001", 86400001, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected, err := url.Parse(dsn)
			if err != nil {
				t.Fatal("owned fixture URL unavailable")
			}
			q := selected.Query()
			if tc.input != "" {
				q.Set("statement_timeout", tc.input)
				q.Set("idle_in_transaction_session_timeout", tc.input)
			}
			selected.RawQuery = q.Encode()
			zero := int32(0)
			s, err := OpenConfigured(ctx, selected.String(), config.Storage{Database: config.DatabaseConfig{MaxConns: 2, MinConns: &zero, MaxConnLifetime: "17m", MaxConnIdleTime: "3m", HealthCheckPeriod: "13s", ConnectTimeout: "4s", AcquireTimeout: "3s", StartupTimeout: "8s", MigrationTimeout: "20s", TLS: config.DatabaseTLS{Mode: "disable"}}})
			if err != nil {
				t.Fatal("actual owned PostgreSQL startup failed")
			}
			defer s.Close()
			facts, known := s.PoolSettingsObservation()
			if !known || facts.MaxConnectionLifetime != 17*time.Minute || facts.MaxConnectionIdleTime != 3*time.Minute || facts.HealthCheckPeriod != 13*time.Second || facts.ConnectTimeout != 4*time.Second || facts.AcquireTimeout != 3*time.Second || facts.StartupTimeout != 8*time.Second || facts.MigrationTimeout != 20*time.Second || facts.TLSMode != "disable" {
				t.Fatal("opened construction settings unavailable or wrong")
			}
			for _, selection := range facts.SessionDefaults {
				if (selection.Source != "") != tc.known || selection.Source != tc.source || tc.known && selection.Value != time.Duration(tc.wantMS)*time.Millisecond {
					t.Fatal("selected startup metadata falsely attributes connection override")
				}
			}
			var statement, idle int64
			if err := s.pool.QueryRow(ctx, `SELECT (extract(epoch FROM current_setting('statement_timeout')::interval)*1000)::bigint, (extract(epoch FROM current_setting('idle_in_transaction_session_timeout')::interval)*1000)::bigint`).Scan(&statement, &idle); err != nil || statement != tc.wantMS || idle != tc.wantMS {
				t.Fatal("real server session did not retain existing selection")
			}
			var wg sync.WaitGroup
			for range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for range 20 {
						if got, known := s.PoolSettingsObservation(); !known || got != facts {
							t.Error("immutable observation changed concurrently")
						}
					}
				}()
			}
			wg.Wait()
			copy := facts
			copy.StatementTimeout = 0
			copy.SessionDefaults[0].Source = "private-canary"
			if got, _ := s.PoolSettingsObservation(); !reflect.DeepEqual(got, facts) {
				t.Fatal("returned observation aliases private facts")
			}
		})
	}
}

func TestPostgresBootUnownedTracerIsUnavailable(t *testing.T) {
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires owned isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, nilTracer := range []bool{false, true} {
		settings, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatal("owned fixture configuration invalid")
		}
		if nilTracer {
			settings.ConnConfig.Tracer = (*acquireDeadlineTracer)(nil)
		}
		// Do not execute/acquire through the deliberately typed-nil tracer.
		settings.MinConns = 0
		pool, err := pgxpool.NewWithConfig(ctx, settings)
		if err != nil {
			t.Fatal("controlled unopened pool construction failed")
		}
		if _, known := (&Store{pool: pool}).PoolSettingsObservation(); known {
			pool.Close()
			t.Fatal("unowned tracer manufactured provenance")
		}
		pool.Close()
	}
}
