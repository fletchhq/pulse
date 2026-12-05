package nock_test

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	fnock "github.com/fletchhq/fletch/nock"
	"github.com/fletchhq/fletch/nock/sqlite"
	"github.com/fletchhq/fletch/quiver"
	"github.com/fletchhq/pulse"
	pulsenock "github.com/fletchhq/pulse/nock"
	"github.com/fletchhq/pulse/pulsetest"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func newSQLite(t *testing.T, opts ...pulsenock.Option) (*pulsenock.Store, *sqlite.DB) {
	t.Helper()
	db := sqlite.Memory(t)
	s, err := pulsenock.New(db, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate is not idempotent: %v", err)
	}
	return s, db
}

func TestSQLiteStoreContract(t *testing.T) {
	pulsetest.StoreContract(t, func(t *testing.T) pulse.Store {
		t.Helper()
		s, _ := newSQLite(t)
		return s
	})
}

// TestPostgresStoreContract runs when PULSE_TEST_POSTGRES_DSN names a
// scratch Postgres database, such as
// postgres://postgres:pulse@127.0.0.1:55432/postgres?sslmode=disable.
func TestPostgresStoreContract(t *testing.T) {
	dsn := os.Getenv("PULSE_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("PULSE_TEST_POSTGRES_DSN is not set")
	}
	std, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { std.Close() })
	db := fnock.Wrap(std, fnock.Postgres)
	n := 0
	pulsetest.StoreContract(t, func(t *testing.T) pulse.Store {
		t.Helper()
		n++
		prefix := "pulse_contract_" + string(rune('a'+n)) + "_"
		s, err := pulsenock.New(db, pulsenock.WithTablePrefix(prefix))
		if err != nil {
			t.Fatal(err)
		}
		drop := func() {
			for _, tb := range []string{"buckets", "entries", "exceptions"} {
				if _, err := std.Exec("DROP TABLE IF EXISTS " + prefix + tb); err != nil {
					t.Fatal(err)
				}
			}
		}
		drop()
		t.Cleanup(drop)
		if err := s.Migrate(context.Background()); err != nil {
			t.Fatal(err)
		}
		return s
	})
}

func TestNewValidates(t *testing.T) {
	db := sqlite.Memory(t)
	if _, err := pulsenock.New(nil); err == nil {
		t.Error("New(nil) succeeded")
	}
	if _, err := pulsenock.New(db, pulsenock.WithTablePrefix("x; DROP")); err == nil || !strings.Contains(err.Error(), "table prefix") {
		t.Errorf("bad prefix: %v", err)
	}
	if _, err := pulsenock.New(fnock.Wrap(db.StdDB(), "mysql")); err == nil || !strings.Contains(err.Error(), "unsupported dialect") {
		t.Errorf("unsupported dialect: %v", err)
	}
	if err := pulsenock.Migrate(context.Background(), db, pulsenock.WithTablePrefix("app_pulse_")); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.StdDB().QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name LIKE 'app_pulse_%'`).Scan(&n); err != nil || n != 3 {
		t.Errorf("Migrate with a prefix made %d tables (%v), want 3", n, err)
	}
}

func TestPruneKeepsMinuteRollupsADay(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	s, _ := newSQLite(t, pulsenock.WithClock(func() time.Time { return now }))
	ctx := context.Background()
	old := now.Add(-30 * time.Hour)
	if err := s.WriteBuckets(ctx, &pulse.Batch{Buckets: []pulse.Bucket{
		{Metric: pulse.Requests, Key: "a", Period: pulse.Minute, Start: old, Count: 1},
		{Metric: pulse.Requests, Key: "a", Period: pulse.Hour, Start: old.Truncate(time.Hour), Count: 1},
		{Metric: pulse.Requests, Key: "a", Period: pulse.Minute, Start: now, Count: 1},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Prune(ctx, 7*pulse.Day); err != nil {
		t.Fatal(err)
	}
	q := pulse.Query{Metric: pulse.Requests, From: old.Add(-time.Hour), To: now.Add(time.Hour)}
	q.Period = pulse.Minute
	if got, _ := s.QueryRollups(ctx, q); len(got) != 1 {
		t.Errorf("minute rollups after Prune: %+v", got)
	}
	q.Period = pulse.Hour
	if got, _ := s.QueryRollups(ctx, q); len(got) != 1 {
		t.Errorf("hour rollups after Prune: %+v", got)
	}
}

func TestPruneJob(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	s, _ := newSQLite(t, pulsenock.WithClock(func() time.Time { return now }))
	ctx := context.Background()
	if err := s.WriteBuckets(ctx, &pulse.Batch{Buckets: []pulse.Bucket{
		{Metric: pulse.Jobs, Key: "q/a", Period: pulse.Day, Start: now.Add(-3 * pulse.Day).Truncate(pulse.Day), Count: 1},
	}}); err != nil {
		t.Fatal(err)
	}
	if (pulsenock.PruneArgs{}).Kind() != "pulse.prune" {
		t.Error("kind")
	}
	run := pulsenock.PruneJob(s)
	if err := run(ctx, &quiver.Job[pulsenock.PruneArgs]{}); err != nil {
		t.Fatal(err)
	}
	q := pulse.Query{Metric: pulse.Jobs, Period: pulse.Day, From: now.Add(-10 * pulse.Day), To: now.Add(pulse.Day)}
	if got, _ := s.QueryRollups(ctx, q); len(got) != 1 {
		t.Errorf("the default 7-day retention pruned a 3-day-old rollup: %+v", got)
	}
	if err := run(ctx, &quiver.Job[pulsenock.PruneArgs]{Args: pulsenock.PruneArgs{OlderThan: pulse.Day}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.QueryRollups(ctx, q); len(got) != 0 {
		t.Errorf("OlderThan was ignored: %+v", got)
	}
}

func TestQueryObserverRecordsAppQueriesOnly(t *testing.T) {
	now := time.Now()
	s, db := newSQLite(t)
	rec := pulse.New(s)
	remove := db.AddObserver(pulsenock.QueryObserver(rec))
	defer remove()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `CREATE TABLE widgets (id INTEGER PRIMARY KEY, name TEXT)`); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := db.ExecContext(ctx, `INSERT INTO widgets (id, name) VALUES (?, 'w')`, i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO nope VALUES (1)`); err == nil {
		t.Fatal("insert into a missing table succeeded")
	}
	for range 2 {
		if err := rec.Flush(ctx); err != nil {
			t.Fatal(err)
		}
	}
	bs, err := s.QueryRollups(ctx, pulse.Window1h.Query(pulse.Queries, now))
	if err != nil {
		t.Fatal(err)
	}
	st := map[string]pulse.Stats{}
	for _, x := range pulse.Summarize(bs) {
		st[x.Key] = x
		if strings.Contains(x.Key, "pulse_") {
			t.Errorf("the store recorded its own statement %q", x.Key)
		}
	}
	if st["INSERT INTO widgets (id, name) VALUES (?...)"].Count != 3 {
		t.Errorf("app inserts: %+v", st)
	}
	if st["INSERT INTO nope VALUES (?)"].Failed != 1 {
		t.Errorf("failed statement: %+v", st)
	}
}

func TestWriteRollsBackOnError(t *testing.T) {
	s, db := newSQLite(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `DROP TABLE pulse_entries`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	err := s.WriteBuckets(ctx, &pulse.Batch{
		Buckets: []pulse.Bucket{{Metric: pulse.Requests, Key: "a", Period: pulse.Minute, Start: now, Count: 1}},
		Entries: []pulse.Entry{{Metric: pulse.Requests, Key: "a", At: now}},
	})
	if err == nil {
		t.Fatal("a write to a dropped table succeeded")
	}
	got, qerr := s.QueryRollups(ctx, pulse.Query{Metric: pulse.Requests, Period: pulse.Minute, From: now, To: now.Add(time.Minute)})
	if qerr != nil {
		t.Fatal(qerr)
	}
	if len(got) != 0 {
		t.Errorf("a failed batch left %+v behind", got)
	}
}
