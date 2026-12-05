package quiver_test

import (
	"context"
	"errors"
	"testing"
	"time"

	fquiver "github.com/fletchhq/fletch/quiver"
	"github.com/fletchhq/pulse"
	pulsequiver "github.com/fletchhq/pulse/quiver"
)

func TestMiddlewareRecordsJobs(t *testing.T) {
	s := pulse.NewMemoryStore()
	rec := pulse.New(s)
	mw := pulsequiver.Middleware(rec)
	ctx := context.Background()
	ok := mw(func(context.Context, *fquiver.RawJob) error { return nil })
	bad := mw(func(context.Context, *fquiver.RawJob) error { return errors.New("smtp down") })
	boom := mw(func(context.Context, *fquiver.RawJob) error { panic("boom") })

	job := &fquiver.RawJob{Kind: "mail.welcome", Queue: "mail"}
	if err := ok(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := bad(ctx, job); err == nil {
		t.Fatal("the middleware hid the handler's error")
	}
	func() {
		defer func() {
			if v := recover(); v != "boom" {
				t.Errorf("panic not re-raised: %v", v)
			}
		}()
		_ = boom(ctx, job)
	}()
	pulsequiver.SampleDepth(ctx, rec, time.Hour, func(context.Context) (map[string]int64, error) {
		return map[string]int64{"mail": 9}, nil
	})
	if err := rec.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	bs, _ := s.QueryRollups(ctx, pulse.Window1h.Query(pulse.Jobs, now))
	st := pulse.Total(bs)
	if st.Count != 3 || st.Failed != 2 || len(pulse.Summarize(bs)) != 1 || pulse.Summarize(bs)[0].Key != "mail/mail.welcome" {
		t.Errorf("jobs %+v", pulse.Summarize(bs))
	}
	ex, _ := s.Exceptions(ctx, pulse.Window1h.Query(pulse.Exceptions, now))
	if len(ex) != 1 || ex[0].Type != "panic" {
		t.Errorf("panic exception %+v", ex)
	}
	depth, _ := s.QueryRollups(ctx, pulse.Window1h.Query(pulse.QueueDepth, now))
	if pulse.Total(depth).Last != 9 {
		t.Errorf("depth %+v", depth)
	}
}
