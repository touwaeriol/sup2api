package guard

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb"

	"github.com/Sub2API-Devs/sup2api/next/plugins/guard/internal/model"
)

// Job ids declared in manifest.json.
const (
	JobRollup  = "rollup"
	JobCleanup = "cleanup"
)

// Retention used by the cleanup job.
const (
	minutelyRetention = 8 * 24 * time.Hour
	longRetention     = 30 * 24 * time.Hour
	rollupLookback    = 26 * time.Hour
)

// usageRecorded is the part of the usage.recorded payload guard uses
// (CONTRACTS §6).
type usageRecorded struct {
	GroupID   int64     `json:"group_id"`
	Model     string    `json:"model"`
	CreatedAt time.Time `json:"created_at"`
}

type statsKey struct {
	minute, group int64
	model         string
}

// statsBatch collects one counter row per minute, group and model (an INSERT
// cannot update a row twice), in the order the events first touch them: the
// order the one statement per event this replaces locked them in.
type statsBatch struct {
	rows  []model.StatsMinutely
	index map[statsKey]int
}

func (b *statsBatch) add(at time.Time, groupID int64, modelName string, requests, blocked int64) {
	minute := minuteOf(at)
	k := statsKey{minute.Unix(), groupID, modelName}
	j, ok := b.index[k]
	if !ok {
		if b.index == nil {
			b.index = make(map[statsKey]int)
		}
		j = len(b.rows)
		b.index[k] = j
		b.rows = append(b.rows, model.StatsMinutely{Minute: minute, GroupID: groupID, Model: modelName})
	}
	b.rows[j].Requests += requests
	b.rows[j].Blocked += blocked
}

// OnEvents implements pluginsdk.EventHandler. Each event is processed once:
// processed_events guards against redelivery, in the same transaction as the
// batched counter update.
func (p *Plugin) OnEvents(ctx context.Context, in *pluginv1.OnEventsRequest) (*pluginv1.OnEventsResponse, error) {
	evs := in.GetEvents()
	if len(evs) == 0 {
		return &pluginv1.OnEventsResponse{}, nil
	}
	db, err := p.db(ctx)
	if err != nil {
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	var last int64
	processed := make([]model.ProcessedEvent, 0, len(evs))
	seen := make(map[int64]struct{}, len(evs))
	for _, ev := range evs {
		id := ev.GetId()
		if id > last {
			last = id
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			processed = append(processed, model.ProcessedEvent{EventID: id})
		}
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		inserted := make(map[int64]bool, len(processed))
		for chunk := range slices.Chunk(processed, pgdb.MaxBatchRows) {
			batch := chunk[:len(chunk):len(chunk)]
			// Empty Returning (RETURNING *) makes GORM reset &batch to length 0
			// and append only the rows PostgreSQL actually inserted.
			res := tx.Clauses(
				clause.OnConflict{Columns: []clause.Column{{Name: "event_id"}}, DoNothing: true},
				clause.Returning{},
			).Create(&batch)
			if res.Error != nil {
				return res.Error
			}
			for _, row := range batch {
				inserted[row.EventID] = true
			}
		}
		if len(inserted) == 0 {
			return nil
		}
		var counts statsBatch
		for _, ev := range evs {
			id := ev.GetId()
			if !inserted[id] {
				continue
			}
			delete(inserted, id)
			if ev.GetType() != "usage.recorded" {
				continue
			}
			var u usageRecorded
			if err := json.Unmarshal([]byte(ev.GetPayloadJson()), &u); err != nil {
				p.log.Warn("guard: bad usage.recorded payload", "event_id", id, "error", err.Error())
				continue
			}
			at := u.CreatedAt
			if at.IsZero() {
				at = time.UnixMilli(ev.GetOccurredAtUnixMs())
			}
			counts.add(at, u.GroupID, u.Model, 1, 0)
		}
		return addStats(tx, counts.rows)
	})
	if err != nil {
		return nil, status.Error(codes.Unavailable, fmt.Sprintf("guard: store events: %v", err))
	}
	return &pluginv1.OnEventsResponse{AckedThroughId: last}, nil
}

// minuteOf is the start of t's minute, as date_trunc('minute', t) (time
// zone offsets are whole minutes; the driver truncates t to microseconds).
func minuteOf(t time.Time) time.Time { return t.UTC().Truncate(time.Minute) }

// addStats adds the counters of rows (one per minute, group and model) to
// stats_minutely, in the order given: the order the rows are locked in.
func addStats(tx *gorm.DB, rows []model.StatsMinutely) error {
	return pgdb.Insert(tx, rows, clause.OnConflict{
		Columns: []clause.Column{{Name: "minute"}, {Name: "group_id"}, {Name: "model"}},
		DoUpdates: clause.Set{
			{Column: clause.Column{Name: "requests"}, Value: gorm.Expr(model.Prefix + "stats_minutely.requests + EXCLUDED.requests")},
			{Column: clause.Column{Name: "blocked"}, Value: gorm.Expr(model.Prefix + "stats_minutely.blocked + EXCLUDED.blocked")},
		},
	})
}

// RunJob implements pluginsdk.JobRunner.
func (p *Plugin) RunJob(ctx context.Context, in *pluginv1.RunJobRequest) (*pluginv1.RunJobResponse, error) {
	db, err := p.db(ctx)
	if err != nil {
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	now := p.now().UTC()
	switch in.GetJobId() {
	case JobRollup:
		// Recompute the hourly rows of the last day from the minutely rows
		// (idempotent; covers late events and the current partial hour).
		hours := db.Model(&model.StatsMinutely{}).
			Select("date_trunc('hour', minute, 'UTC'), group_id, model, sum(requests), sum(blocked)").
			Where("minute >= date_trunc('hour', ?::timestamptz, 'UTC')", now.Add(-rollupLookback)).
			Group("1, 2, 3")
		res := pgdb.InsertSelect(db, model.Prefix+"stats_hourly", []string{"hour", "group_id", "model", "requests", "blocked"}, hours,
			&clause.OnConflict{Columns: []clause.Column{{Name: "hour"}, {Name: "group_id"}, {Name: "model"}},
				DoUpdates: clause.AssignmentColumns([]string{"requests", "blocked"})})
		if res.Error != nil {
			return nil, status.Errorf(codes.Internal, "rollup: %v", res.Error)
		}
		return &pluginv1.RunJobResponse{Message: fmt.Sprintf("rolled up %d hourly rows", res.RowsAffected)}, nil
	case JobCleanup:
		var total int64
		for _, q := range []struct {
			model  any
			column string
			before time.Time
		}{
			{&model.StatsMinutely{}, "minute", now.Add(-minutelyRetention)},
			{&model.StatsHourly{}, "hour", now.Add(-longRetention)},
			{&model.BlockLog{}, "occurred_at", now.Add(-longRetention)},
			{&model.ProcessedEvent{}, "processed_at", now.Add(-longRetention)},
		} {
			res := db.Where(clause.Lt{Column: clause.Column{Name: q.column}, Value: q.before}).Delete(q.model)
			if res.Error != nil {
				return nil, status.Errorf(codes.Internal, "cleanup: %v", res.Error)
			}
			total += res.RowsAffected
		}
		return &pluginv1.RunJobResponse{Message: fmt.Sprintf("deleted %d rows", total)}, nil
	default:
		return nil, status.Errorf(codes.NotFound, "unknown job %q", in.GetJobId())
	}
}
