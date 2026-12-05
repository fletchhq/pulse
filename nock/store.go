// Package nock keeps Pulse rollups in SQLite or Postgres through a Nock
// database, and records the statements a Nock database runs.
//
//	db, _ := sqlite.Open("file:app.db")
//	store, _ := pulsenock.New(db)
//	if err := store.Migrate(ctx); err != nil { ... }
//	rec := pulse.New(store)
//	db.AddObserver(pulsenock.QueryObserver(rec))
//
// Rollups are merged with INSERT ... ON CONFLICT upserts, so several nodes
// can share one database.
package nock

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	fnock "github.com/fletchhq/fletch/nock"
	"github.com/fletchhq/pulse"
)

// Option configures a Store.
type Option func(*Store)

// WithTablePrefix names the tables <prefix>buckets, <prefix>entries, and
// <prefix>exceptions. Default "pulse_".
func WithTablePrefix(p string) Option { return func(s *Store) { s.prefix = p } }

// WithClock sets the clock Prune measures age against. Default time.Now.
func WithClock(now func() time.Time) Option {
	return func(s *Store) {
		if now != nil {
			s.now = now
		}
	}
}

// Store is a pulse.Store on a Nock database or transaction.
type Store struct {
	db     fnock.Executor
	pg     bool
	prefix string
	now    func() time.Time
}

var _ pulse.Store = (*Store)(nil)

var prefixRE = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// New returns a Store on db. db's dialect must be SQLite or Postgres.
func New(db fnock.Executor, opts ...Option) (*Store, error) {
	if db == nil {
		return nil, errors.New("pulse/nock: nil database")
	}
	s := &Store{db: db, prefix: "pulse_", now: time.Now}
	for _, o := range opts {
		if o != nil {
			o(s)
		}
	}
	switch db.Dialect() {
	case fnock.Postgres:
		s.pg = true
	case fnock.SQLite:
	default:
		return nil, fmt.Errorf("pulse/nock: unsupported dialect %q", db.Dialect())
	}
	if !prefixRE.MatchString(s.prefix) {
		return nil, fmt.Errorf("pulse/nock: table prefix %q must match %s", s.prefix, prefixRE)
	}
	return s, nil
}

// Migrate creates the tables and indexes of a Store on db if they do not
// exist.
func Migrate(ctx context.Context, db fnock.Executor, opts ...Option) error {
	s, err := New(db, opts...)
	if err != nil {
		return err
	}
	return s.Migrate(ctx)
}

const histCols = pulse.HistogramBins

func (s *Store) t(name string) string { return s.prefix + name }

// Migrate creates the Store's tables and indexes if they do not exist.
func (s *Store) Migrate(ctx context.Context) error {
	var h strings.Builder
	for i := range histCols {
		fmt.Fprintf(&h, ", h%d BIGINT NOT NULL DEFAULT 0", i)
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS ` + s.t("buckets") + ` (
			metric TEXT NOT NULL,
			name TEXT NOT NULL,
			period_ns BIGINT NOT NULL,
			start_ns BIGINT NOT NULL,
			n BIGINT NOT NULL DEFAULT 0,
			failed BIGINT NOT NULL DEFAULT 0,
			client_errors BIGINT NOT NULL DEFAULT 0,
			slow BIGINT NOT NULL DEFAULT 0,
			total BIGINT NOT NULL DEFAULT 0,
			max_v BIGINT NOT NULL DEFAULT 0,
			last_v BIGINT NOT NULL DEFAULT 0` + h.String() + `,
			PRIMARY KEY (metric, period_ns, start_ns, name)
		)`,
		`CREATE INDEX IF NOT EXISTS ` + s.t("buckets_start") + ` ON ` + s.t("buckets") + ` (start_ns)`,
		`CREATE TABLE IF NOT EXISTS ` + s.t("entries") + ` (
			metric TEXT NOT NULL,
			name TEXT NOT NULL,
			at_ns BIGINT NOT NULL,
			duration_ns BIGINT NOT NULL,
			detail TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS ` + s.t("entries_metric_at") + ` ON ` + s.t("entries") + ` (metric, at_ns)`,
		`CREATE TABLE IF NOT EXISTS ` + s.t("exceptions") + ` (
			fingerprint TEXT PRIMARY KEY,
			type TEXT NOT NULL,
			message TEXT NOT NULL,
			location TEXT NOT NULL,
			stack TEXT NOT NULL,
			n BIGINT NOT NULL,
			first_seen_ns BIGINT NOT NULL,
			last_seen_ns BIGINT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS ` + s.t("exceptions_last_seen") + ` ON ` + s.t("exceptions") + ` (last_seen_ns)`,
	}
	for _, q := range stmts {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("pulse/nock: migrate: %w", err)
		}
	}
	return nil
}

// bind rewrites ? placeholders as $n for Postgres. The Store's statements
// have no ? inside literals.
func (s *Store) bind(q string) string {
	if !s.pg {
		return q
	}
	var b strings.Builder
	n := 0
	for _, c := range q {
		if c == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(c)
	}
	return b.String()
}

func (s *Store) greatest(a, b string) string {
	if s.pg {
		return "GREATEST(" + a + ", " + b + ")"
	}
	return "MAX(" + a + ", " + b + ")"
}

func (s *Store) least(a, b string) string {
	if s.pg {
		return "LEAST(" + a + ", " + b + ")"
	}
	return "MIN(" + a + ", " + b + ")"
}

func (s *Store) upsertBucketSQL() string {
	t := s.t("buckets")
	cols := []string{"metric", "name", "period_ns", "start_ns", "n", "failed", "client_errors", "slow", "total", "max_v", "last_v"}
	for i := range histCols {
		cols = append(cols, "h"+strconv.Itoa(i))
	}
	set := []string{"max_v = " + s.greatest(t+".max_v", "excluded.max_v"), "last_v = excluded.last_v"}
	for _, c := range cols {
		switch c {
		case "metric", "name", "period_ns", "start_ns", "max_v", "last_v":
		default:
			set = append(set, c+" = "+t+"."+c+" + excluded."+c)
		}
	}
	return s.bind(`INSERT INTO ` + t + ` (` + strings.Join(cols, ", ") + `) VALUES (` +
		strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ") + `)
		ON CONFLICT (metric, period_ns, start_ns, name) DO UPDATE SET ` + strings.Join(set, ", "))
}

func (s *Store) upsertExceptionSQL() string {
	t := s.t("exceptions")
	newer := "excluded.last_seen_ns >= " + t + ".last_seen_ns"
	pick := func(c string) string {
		return c + " = CASE WHEN " + newer + " THEN excluded." + c + " ELSE " + t + "." + c + " END"
	}
	return s.bind(`INSERT INTO ` + t + ` (fingerprint, type, message, location, stack, n, first_seen_ns, last_seen_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (fingerprint) DO UPDATE SET ` + strings.Join([]string{
		pick("message"), pick("location"), pick("stack"),
		"n = " + t + ".n + excluded.n",
		"first_seen_ns = " + s.least(t+".first_seen_ns", "excluded.first_seen_ns"),
		"last_seen_ns = " + s.greatest(t+".last_seen_ns", "excluded.last_seen_ns"),
	}, ", "))
}

// WriteBuckets implements pulse.Store. On a database it writes the batch
// in one transaction.
func (s *Store) WriteBuckets(ctx context.Context, b *pulse.Batch) (err error) {
	ex := s.db
	if db, ok := s.db.(fnock.DB); ok {
		tx, berr := db.BeginTx(ctx, nil)
		if berr != nil {
			return fmt.Errorf("pulse/nock: begin: %w", berr)
		}
		defer func() {
			if err != nil {
				_ = tx.Rollback()
			}
		}()
		ex = tx
		defer func() {
			if err == nil {
				err = tx.Commit()
			}
		}()
	}
	if len(b.Buckets) > 0 {
		q := s.upsertBucketSQL()
		for i := range b.Buckets {
			bk := &b.Buckets[i]
			args := []any{string(bk.Metric), bk.Key, int64(bk.Period), bk.Start.UnixNano(), bk.Count, bk.Failed, bk.ClientErrors, bk.Slow, bk.Sum, bk.Max, bk.Last}
			for _, h := range bk.Hist {
				args = append(args, h)
			}
			if _, err := ex.ExecContext(ctx, q, args...); err != nil {
				return fmt.Errorf("pulse/nock: write bucket: %w", err)
			}
		}
	}
	if len(b.Entries) > 0 {
		q := s.bind(`INSERT INTO ` + s.t("entries") + ` (metric, name, at_ns, duration_ns, detail) VALUES (?, ?, ?, ?, ?)`)
		for _, e := range b.Entries {
			if _, err := ex.ExecContext(ctx, q, string(e.Metric), e.Key, e.At.UnixNano(), int64(e.Duration), e.Detail); err != nil {
				return fmt.Errorf("pulse/nock: write entry: %w", err)
			}
		}
	}
	if len(b.Exceptions) > 0 {
		q := s.upsertExceptionSQL()
		for _, x := range b.Exceptions {
			stack, err := json.Marshal(x.Stack)
			if err != nil {
				return err
			}
			if _, err := ex.ExecContext(ctx, q, x.Fingerprint, x.Type, x.Message, x.Location, string(stack), x.Count, x.FirstSeen.UnixNano(), x.LastSeen.UnixNano()); err != nil {
				return fmt.Errorf("pulse/nock: write exception: %w", err)
			}
		}
	}
	return nil
}

// QueryRollups implements pulse.Store.
func (s *Store) QueryRollups(ctx context.Context, q pulse.Query) ([]pulse.Bucket, error) {
	cols := "metric, name, period_ns, start_ns, n, failed, client_errors, slow, total, max_v, last_v"
	for i := range histCols {
		cols += ", h" + strconv.Itoa(i)
	}
	stmt := `SELECT ` + cols + ` FROM ` + s.t("buckets") + ` WHERE metric = ? AND period_ns = ? AND start_ns >= ? AND start_ns < ?`
	args := []any{string(q.Metric), int64(q.Period), q.From.UnixNano(), q.To.UnixNano()}
	if q.Key != "" {
		stmt += ` AND name = ?`
		args = append(args, q.Key)
	}
	rows, err := s.db.QueryContext(ctx, s.bind(stmt+` ORDER BY start_ns, name`), args...)
	if err != nil {
		return nil, fmt.Errorf("pulse/nock: query rollups: %w", err)
	}
	defer rows.Close()
	var out []pulse.Bucket
	for rows.Next() {
		var b pulse.Bucket
		var metric string
		var period, start int64
		dst := []any{&metric, &b.Key, &period, &start, &b.Count, &b.Failed, &b.ClientErrors, &b.Slow, &b.Sum, &b.Max, &b.Last}
		for i := range b.Hist {
			dst = append(dst, &b.Hist[i])
		}
		if err := rows.Scan(dst...); err != nil {
			return nil, err
		}
		b.Metric, b.Period, b.Start = pulse.Metric(metric), time.Duration(period), time.Unix(0, start).UTC()
		out = append(out, b)
	}
	return out, rows.Err()
}

// TopSlow implements pulse.Store.
func (s *Store) TopSlow(ctx context.Context, q pulse.Query) ([]pulse.SlowGroup, error) {
	t := s.t("entries")
	from, to := q.From.UnixNano(), q.To.UnixNano()
	stmt := `SELECT e.name, COUNT(*), MAX(e.duration_ns), MAX(e.at_ns),
		(SELECT d.detail FROM ` + t + ` d WHERE d.metric = e.metric AND d.name = e.name AND d.at_ns >= ? AND d.at_ns < ? ORDER BY d.duration_ns DESC LIMIT 1)
		FROM ` + t + ` e WHERE e.metric = ? AND e.at_ns >= ? AND e.at_ns < ?`
	all := []any{from, to, string(q.Metric), from, to}
	if q.Key != "" {
		stmt += ` AND e.name = ?`
		all = append(all, q.Key)
	}
	stmt += ` GROUP BY e.metric, e.name ORDER BY 3 DESC, e.name LIMIT ?`
	all = append(all, q.LimitOr(10))
	rows, err := s.db.QueryContext(ctx, s.bind(stmt), all...)
	if err != nil {
		return nil, fmt.Errorf("pulse/nock: top slow: %w", err)
	}
	defer rows.Close()
	var out []pulse.SlowGroup
	for rows.Next() {
		var g pulse.SlowGroup
		var maxNS, lastNS int64
		var detail sql.NullString
		if err := rows.Scan(&g.Key, &g.Count, &maxNS, &lastNS, &detail); err != nil {
			return nil, err
		}
		g.Max, g.Last, g.Detail = time.Duration(maxNS), time.Unix(0, lastNS).UTC(), detail.String
		out = append(out, g)
	}
	return out, rows.Err()
}

// Exceptions implements pulse.Store.
func (s *Store) Exceptions(ctx context.Context, q pulse.Query) ([]pulse.ExceptionGroup, error) {
	x, b := s.t("exceptions"), s.t("buckets")
	stmt := `SELECT x.fingerprint, x.type, x.message, x.location, x.stack, x.n, x.first_seen_ns, x.last_seen_ns, COALESCE(SUM(b.n), 0) AS total
		FROM ` + x + ` x LEFT JOIN ` + b + ` b ON b.metric = ? AND b.name = x.fingerprint AND b.period_ns = ? AND b.start_ns >= ? AND b.start_ns < ?
		WHERE x.last_seen_ns >= ? AND x.first_seen_ns < ?`
	args := []any{string(pulse.Exceptions), int64(q.Period), q.From.UnixNano(), q.To.UnixNano(), q.From.UnixNano(), q.To.UnixNano()}
	if q.Key != "" {
		stmt += ` AND x.fingerprint = ?`
		args = append(args, q.Key)
	}
	stmt += ` GROUP BY x.fingerprint, x.type, x.message, x.location, x.stack, x.n, x.first_seen_ns, x.last_seen_ns
		ORDER BY total DESC, x.last_seen_ns DESC, x.fingerprint LIMIT ?`
	args = append(args, q.LimitOr(10))
	rows, err := s.db.QueryContext(ctx, s.bind(stmt), args...)
	if err != nil {
		return nil, fmt.Errorf("pulse/nock: exceptions: %w", err)
	}
	defer rows.Close()
	var out []pulse.ExceptionGroup
	for rows.Next() {
		var g pulse.ExceptionGroup
		var stack string
		var first, last int64
		if err := rows.Scan(&g.Fingerprint, &g.Type, &g.Message, &g.Location, &stack, &g.Count, &first, &last, &g.Total); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(stack), &g.Stack); err != nil {
			return nil, fmt.Errorf("pulse/nock: exception %s stack: %w", g.Fingerprint, err)
		}
		g.FirstSeen, g.LastSeen = time.Unix(0, first).UTC(), time.Unix(0, last).UTC()
		out = append(out, g)
	}
	return out, rows.Err()
}

// PruneBefore implements pulse.Store.
func (s *Store) PruneBefore(ctx context.Context, t time.Time) error {
	return s.prune(ctx, t, t)
}

// Prune deletes what is older than olderThan, and minute rollups older
// than a day, which no dashboard window reads.
func (s *Store) Prune(ctx context.Context, olderThan time.Duration) error {
	now := s.now()
	return s.prune(ctx, now.Add(-olderThan), now.Add(-min(olderThan, pulse.Day)))
}

func (s *Store) prune(ctx context.Context, t, minute time.Time) error {
	tn := t.UnixNano()
	stmts := []struct {
		q    string
		args []any
	}{
		{`DELETE FROM ` + s.t("buckets") + ` WHERE start_ns + period_ns <= ?`, []any{tn}},
		{`DELETE FROM ` + s.t("buckets") + ` WHERE period_ns = ? AND start_ns + period_ns <= ?`, []any{int64(pulse.Minute), minute.UnixNano()}},
		{`DELETE FROM ` + s.t("entries") + ` WHERE at_ns < ?`, []any{tn}},
		{`DELETE FROM ` + s.t("exceptions") + ` WHERE last_seen_ns < ?`, []any{tn}},
	}
	for _, st := range stmts {
		if _, err := s.db.ExecContext(ctx, s.bind(st.q), st.args...); err != nil {
			return fmt.Errorf("pulse/nock: prune: %w", err)
		}
	}
	return nil
}
