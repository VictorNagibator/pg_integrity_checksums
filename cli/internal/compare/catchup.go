package compare

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
)

// ErrNoSubscriptionSlot is returned by SubscriptionSlots when there is no
// slot to wait for.
var ErrNoSubscriptionSlot = errors.New("target has no subscription with a slot in this database")

// SlotState is the position of one replication slot.
type SlotState struct {
	Name              string `json:"name"`
	ConfirmedFlushLSN string `json:"confirmed_flush_lsn"`
	CaughtUp          bool   `json:"caught_up"`
}

// Catchup is the result of WaitForCatchup.
type Catchup struct {
	TargetLSN     string      `json:"target_lsn" jsonschema:"pg_current_wal_lsn() of source when the call started"`
	CaughtUp      bool        `json:"caught_up"`
	WaitedSeconds float64     `json:"waited_seconds"`
	Slots         []SlotState `json:"slots"`
}

// CatchupPoll is how often WaitForCatchup reads the slots.  Tests shorten it.
var CatchupPoll = 500 * time.Millisecond

// SubscriptionSlots returns the slots of target's subscriptions.
func SubscriptionSlots(ctx context.Context, target *pgdb.Side) ([]string, error) {
	subs, err := target.Subscriptions(ctx)
	if err != nil {
		return nil, fmt.Errorf("target: %w", err)
	}
	var slots []string
	for _, sub := range subs {
		if sub.Slot != "" {
			slots = append(slots, sub.Slot)
		}
	}
	if len(slots) == 0 {
		return nil, ErrNoSubscriptionSlot
	}
	return slots, nil
}

// WaitForCatchup waits until the slots on source have confirmed the WAL
// position that source had when the call started, or until timeout; CaughtUp
// says which.  source must have a free connection: the slots are read outside
// a snapshot, because every poll must see them as they are now.  onPoll, when
// set, is called before each wait with the number of polls so far.
func WaitForCatchup(ctx context.Context, source *sql.DB, slots []string, timeout time.Duration,
	onPoll func(polls int, lsn string)) (Catchup, error) {
	lsn, err := pgdb.CurrentWALLSN(ctx, source)
	if err != nil {
		return Catchup{}, fmt.Errorf("source: read the current WAL position (source must be the primary): %w", err)
	}
	out := Catchup{TargetLSN: lsn}
	start := time.Now()
	deadline := start.Add(timeout)
	for poll := 1; ; poll++ {
		positions, err := pgdb.SlotPositions(ctx, source, slots, lsn)
		if err != nil {
			return Catchup{}, fmt.Errorf("source: %w", err)
		}
		have := map[string]bool{}
		out.Slots = out.Slots[:0]
		out.CaughtUp = true
		for _, p := range positions {
			have[p.Name] = true
			out.Slots = append(out.Slots, SlotState{p.Name, p.ConfirmedFlushLSN, p.CaughtUp})
			out.CaughtUp = out.CaughtUp && p.CaughtUp
		}
		var missing []string
		for _, name := range slots {
			if !have[name] {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			return Catchup{}, fmt.Errorf("source has no replication slot %s", strings.Join(missing, ", "))
		}
		out.WaitedSeconds = time.Since(start).Round(time.Millisecond).Seconds()
		if out.CaughtUp || !time.Now().Before(deadline) {
			return out, nil
		}
		if onPoll != nil {
			onPoll(poll, lsn)
		}
		select {
		case <-ctx.Done():
			return Catchup{}, ctx.Err()
		case <-time.After(CatchupPoll):
		}
	}
}
