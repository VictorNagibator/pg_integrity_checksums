package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/compare"
)

// The tools of this file check what the table checksums cannot: that the two
// databases can be compared at all (check_prerequisites), that a logical
// replica has caught up (wait_for_catchup), and that sequences match
// (compare_sequences).

func (s *Server) addReplicaTools(srv *mcp.Server, readOnly func(string) *mcp.ToolAnnotations) {
	mcp.AddTool(srv, &mcp.Tool{
		Name: "check_prerequisites",
		Description: "Check that source and target can be compared: extension versions and server encodings, and, when target is a logical replication subscriber, " +
			"that its subscriptions are enabled, their tables are ready and the publications on source send whole tables.  Call it first.",
		Annotations: readOnly("Check prerequisites"),
	}, s.checkPrerequisites)
	mcp.AddTool(srv, &mcp.Tool{
		Name: "wait_for_catchup",
		Description: "Wait until the logical replication slots of target's subscriptions (or the given slots) have confirmed source's current WAL position, " +
			"so that rows written on source before the call are on target.  Returns caught_up false after timeout_seconds.",
		Annotations: readOnly("Wait for replica catch-up"),
	}, s.waitForCatchup)
	mcp.AddTool(srv, &mcp.Tool{
		Name: "compare_sequences",
		Description: "Compare the sequences of the scope (definition and last value) between source and target.  " +
			"Logical replication does not keep sequences up to date, so on a subscriber they differ unless synchronized (PostgreSQL 19: ALTER SUBSCRIPTION ... REFRESH SEQUENCES); after a dump and restore they must be equal.",
		Annotations: readOnly("Compare sequences"),
	}, s.compareSequences)
}

// ---- check_prerequisites

type prerequisitesIn struct{}

func (s *Server) checkPrerequisites(ctx context.Context, _ *mcp.CallToolRequest, _ prerequisitesIn) (*mcp.CallToolResult, compare.Prerequisites, error) {
	s.call.Lock()
	defer s.call.Unlock()
	ss, err := s.begin(ctx)
	if err != nil {
		return nil, compare.Prerequisites{}, err
	}
	defer ss.close()
	out, err := compare.CheckPrerequisites(ctx, ss.source, ss.target, s.cfg.Scope)
	return nil, out, err
}

// ---- wait_for_catchup

type catchupIn struct {
	Slots          []string `json:"slots,omitempty" jsonschema:"replication slots on source to wait for; by default the slots of target's subscriptions"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty" jsonschema:"how long to wait (default 60, at most 600)"`
}

type catchupOut struct {
	compare.Catchup
	Hint string `json:"hint,omitempty"`
}

const (
	defaultCatchupTimeout = 60
	maxCatchupTimeout     = 600
)

func (s *Server) waitForCatchup(ctx context.Context, req *mcp.CallToolRequest, in catchupIn) (*mcp.CallToolResult, catchupOut, error) {
	timeout, err := clampLimit(in.TimeoutSeconds, defaultCatchupTimeout, maxCatchupTimeout)
	if err != nil {
		return nil, catchupOut{}, fmt.Errorf("timeout_seconds: %w", err)
	}
	s.call.Lock()
	defer s.call.Unlock()

	slots := in.Slots
	if len(slots) == 0 {
		ss, err := s.begin(ctx)
		if err != nil {
			return nil, catchupOut{}, err
		}
		slots, err = compare.SubscriptionSlots(ctx, ss.target)
		ss.close()
		if errors.Is(err, compare.ErrNoSubscriptionSlot) {
			return nil, catchupOut{}, fmt.Errorf("%w; pass slots", err)
		}
		if err != nil {
			return nil, catchupOut{}, err
		}
	} else if err := s.connect(ctx); err != nil {
		return nil, catchupOut{}, err
	}

	var onPoll func(int, string)
	if token := req.Params.GetProgressToken(); token != nil {
		onPoll = func(polls int, lsn string) {
			req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
				ProgressToken: token, Progress: float64(polls),
				Message: fmt.Sprintf("waiting for %d slot(s) to confirm %s", len(slots), lsn),
			})
		}
	}
	res, err := compare.WaitForCatchup(ctx, s.source, slots, time.Duration(timeout)*time.Second, onPoll)
	if err != nil {
		return nil, catchupOut{}, err
	}
	out := catchupOut{Catchup: res}
	if !out.CaughtUp {
		out.Hint = "the slots did not confirm the position in time.  A subscriber that stays behind is usually stopped by an apply error " +
			"(a conflict) or a disabled subscription; check_prerequisites and the subscriber's server log say which"
	}
	return nil, out, nil
}

// ---- compare_sequences

type sequencesIn struct {
	IncludeEqual bool `json:"include_equal,omitempty" jsonschema:"also list the equal sequences"`
	Limit        int  `json:"limit,omitempty" jsonschema:"most sequences to list (default 100, at most 10000)"`
}

type sequencesOut struct {
	Summary   compare.SequenceSummary `json:"summary"`
	Sequences []compare.Sequence      `json:"sequences"`
	Truncated bool                    `json:"truncated,omitempty"`
	Warnings  []string                `json:"warnings,omitempty"`
}

func (s *Server) compareSequences(ctx context.Context, _ *mcp.CallToolRequest, in sequencesIn) (*mcp.CallToolResult, sequencesOut, error) {
	limit, err := clampLimit(in.Limit, defaultTableLimit, maxTableLimit)
	if err != nil {
		return nil, sequencesOut{}, err
	}
	s.call.Lock()
	defer s.call.Unlock()
	ss, err := s.begin(ctx)
	if err != nil {
		return nil, sequencesOut{}, err
	}
	defer ss.close()

	all, summary, err := compare.Sequences(ctx, ss.source, ss.target, s.cfg.Scope)
	if err != nil {
		return nil, sequencesOut{}, err
	}
	out := sequencesOut{Summary: summary, Sequences: []compare.Sequence{}, Warnings: ss.warnings}
	for _, o := range all {
		if o.Status == compare.Equal && !in.IncludeEqual {
			continue
		}
		if len(out.Sequences) == limit {
			out.Truncated = true
			break
		}
		out.Sequences = append(out.Sequences, o)
	}
	return nil, out, nil
}
