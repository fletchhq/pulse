package nock

import (
	"context"
	"strings"
	"time"

	fnock "github.com/fletchhq/fletch/nock"
	"github.com/fletchhq/fletch/quiver"
	"github.com/fletchhq/pulse"
)

// QueryObserver records every statement a Nock database runs with
// rec.RecordQuery, except those on tables named with tablePrefix (default
// "pulse_"), so a Store on the same database does not record itself.
func QueryObserver(rec *pulse.Recorder, tablePrefix ...string) fnock.QueryObserver {
	prefix := "pulse_"
	if len(tablePrefix) > 0 && tablePrefix[0] != "" {
		prefix = tablePrefix[0]
	}
	return fnock.QueryObserverFunc(func(e fnock.QueryEvent) {
		if strings.Contains(e.SQL, prefix) {
			return
		}
		rec.RecordQuery(context.Background(), e.SQL, e.Duration, e.Err)
	})
}

// PruneArgs is the Quiver job PruneJob handles.
type PruneArgs struct {
	// OlderThan is the retention; 0 is seven days.
	OlderThan time.Duration `json:"older_than,omitempty"`
}

// Kind implements quiver.JobArgs.
func (PruneArgs) Kind() string { return "pulse.prune" }

// PruneJob returns a Quiver handler that prunes s:
//
//	quiver.Handle(q, pulsenock.PruneJob(store))
func PruneJob(s *Store) func(ctx context.Context, job *quiver.Job[PruneArgs]) error {
	return func(ctx context.Context, job *quiver.Job[PruneArgs]) error {
		d := job.Args.OlderThan
		if d <= 0 {
			d = 7 * pulse.Day
		}
		return s.Prune(ctx, d)
	}
}
