package mcpserver

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/compare"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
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
			"Logical replication does not copy sequences, so on a subscriber they differ unless synchronized; after a dump and restore they must be equal.",
		Annotations: readOnly("Compare sequences"),
	}, s.compareSequences)
}

// ---- check_prerequisites

type prerequisitesIn struct{}

type finding struct {
	Severity string `json:"severity" jsonschema:"error: table checksums will differ although the data may not, or the comparison cannot run; warning: they may; info"`
	Check    string `json:"check"`
	Message  string `json:"message"`
}

type sideOut struct {
	compare.SideInfo
	ServerEncoding string `json:"server_encoding"`
	InRecovery     bool   `json:"in_recovery" jsonschema:"the server is a standby"`
}

type subscriptionOut struct {
	Name         string   `json:"name"`
	Enabled      bool     `json:"enabled"`
	Slot         string   `json:"slot,omitempty"`
	Publications []string `json:"publications"`
	NotReady     []string `json:"not_ready,omitempty" jsonschema:"tables whose initial copy is not done, with their state"`
}

type prerequisitesOut struct {
	OK            bool              `json:"ok" jsonschema:"no finding of severity error"`
	Source        sideOut           `json:"source"`
	Target        sideOut           `json:"target"`
	Subscriptions []subscriptionOut `json:"subscriptions" jsonschema:"subscriptions of the target database"`
	Findings      []finding         `json:"findings"`
}

// maxListed caps the table names quoted in one finding.
const maxListed = 20

func listed(names []string) string {
	if len(names) <= maxListed {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:maxListed], ", ") + fmt.Sprintf(" and %d more", len(names)-maxListed)
}

func (s *Server) checkPrerequisites(ctx context.Context, _ *mcp.CallToolRequest, _ prerequisitesIn) (*mcp.CallToolResult, prerequisitesOut, error) {
	s.call.Lock()
	defer s.call.Unlock()
	ss, err := s.begin(ctx)
	if err != nil {
		return nil, prerequisitesOut{}, err
	}
	defer ss.close()

	out := prerequisitesOut{Subscriptions: []subscriptionOut{}, Findings: []finding{}}
	add := func(severity, check, format string, args ...any) {
		out.Findings = append(out.Findings, finding{severity, check, fmt.Sprintf(format, args...)})
	}
	for _, side := range []struct {
		cs  *pgdb.Side
		out *sideOut
		tag string
	}{{ss.source, &out.Source, "source"}, {ss.target, &out.Target, "target"}} {
		side.out.SideInfo = compare.SideInfo{Database: side.cs.Database, ExtensionVersion: side.cs.ExtensionVersion, PostgresVersion: side.cs.PostgresVersion}
		if side.out.ServerEncoding, err = side.cs.ServerEncoding(ctx); err != nil {
			return nil, prerequisitesOut{}, fmt.Errorf("%s: %w", side.tag, err)
		}
		if side.out.InRecovery, err = side.cs.InRecovery(ctx); err != nil {
			return nil, prerequisitesOut{}, fmt.Errorf("%s: %w", side.tag, err)
		}
	}

	if out.Source.ExtensionVersion != out.Target.ExtensionVersion {
		add("warning", "extension_version",
			"source has extension %s, target %s.  Releases that changed checksum values (see the upgrading notes) make equal rows differ; use the same version on both sides",
			out.Source.ExtensionVersion, out.Target.ExtensionVersion)
	}
	if out.Source.ServerEncoding != out.Target.ServerEncoding {
		add("error", "server_encoding",
			"source encoding %s, target %s.  Text is hashed as stored, so every table with text differs",
			out.Source.ServerEncoding, out.Target.ServerEncoding)
	}
	if out.Source.InRecovery {
		add("info", "source_standby", "source is a standby: wait_for_catchup needs the primary as source")
	}

	var subs []pgdb.Subscription
	if err := ss.target.Guard(ctx, func() (err error) {
		subs, err = ss.target.Subscriptions(ctx)
		return err
	}); err != nil {
		add("warning", "subscriptions", "cannot read the subscriptions of target: %v", err)
		out.OK = !hasErrors(out.Findings)
		return nil, out, nil
	}
	if len(subs) == 0 {
		add("info", "subscriptions",
			"target has no subscription in this database: it is not a logical replica, which is fine for a restored dump or a migration")
		out.OK = !hasErrors(out.Findings)
		return nil, out, nil
	}

	var pubNames []string
	seen := map[string]bool{}
	for _, sub := range subs {
		out.Subscriptions = append(out.Subscriptions, subscriptionOut{sub.Name, sub.Enabled, sub.Slot, sub.Publications, sub.NotReady})
		if !sub.Enabled {
			add("error", "subscription_disabled",
				"subscription %s is disabled, so target does not receive changes (an apply error with disable_on_error disables it; the server log says why)", sub.Name)
		}
		if len(sub.NotReady) > 0 {
			add("error", "subscription_tables_not_ready",
				"subscription %s has tables whose initial copy is not done: %s", sub.Name, listed(sub.NotReady))
		}
		for _, p := range sub.Publications {
			if !seen[p] {
				seen[p] = true
				pubNames = append(pubNames, p)
			}
		}
	}
	add("info", "sequences", "logical replication does not copy sequences: compare_sequences reports them as different unless they are synchronized")

	var pubs []pgdb.Publication
	if err := ss.source.Guard(ctx, func() (err error) {
		pubs, err = ss.source.Publications(ctx, pubNames)
		return err
	}); err != nil {
		add("warning", "publications", "cannot read the publications on source: %v", err)
		out.OK = !hasErrors(out.Findings)
		return nil, out, nil
	}
	found := map[string]bool{}
	for _, p := range pubs {
		found[p.Name] = true
		for _, op := range p.NotPublished {
			severity := "error"
			if op == "truncate" {
				severity = "warning"
			}
			add(severity, "publication_operations",
				"publication %s does not publish %s, so such changes on source are not applied on target", p.Name, op)
		}
		if len(p.RowFilters) > 0 {
			add("error", "publication_row_filter",
				"publication %s sends only the rows matching a filter of %s: their checksums differ by design", p.Name, listed(p.RowFilters))
		}
		if len(p.ColumnLists) > 0 {
			add("error", "publication_column_list",
				"publication %s sends only some columns of %s: their checksums differ by design", p.Name, listed(p.ColumnLists))
		}
	}
	for _, name := range pubNames {
		if !found[name] {
			add("warning", "publication_missing",
				"publication %s of target's subscriptions is not in the source database: is source the publisher?", name)
		}
	}
	out.OK = !hasErrors(out.Findings)
	return nil, out, nil
}

func hasErrors(fs []finding) bool {
	for _, f := range fs {
		if f.Severity == "error" {
			return true
		}
	}
	return false
}

// ---- wait_for_catchup

type catchupIn struct {
	Slots          []string `json:"slots,omitempty" jsonschema:"replication slots on source to wait for; by default the slots of target's subscriptions"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty" jsonschema:"how long to wait (default 60, at most 600)"`
}

type slotOut struct {
	Name              string `json:"name"`
	ConfirmedFlushLSN string `json:"confirmed_flush_lsn"`
	CaughtUp          bool   `json:"caught_up"`
}

type catchupOut struct {
	TargetLSN     string    `json:"target_lsn" jsonschema:"pg_current_wal_lsn() of source when the call started"`
	CaughtUp      bool      `json:"caught_up"`
	WaitedSeconds float64   `json:"waited_seconds"`
	Slots         []slotOut `json:"slots"`
	Hint          string    `json:"hint,omitempty"`
}

const (
	defaultCatchupTimeout = 60
	maxCatchupTimeout     = 600
)

// catchupPoll is how often wait_for_catchup reads the slots.
var catchupPoll = 500 * time.Millisecond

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
		subs, err := ss.target.Subscriptions(ctx)
		ss.close()
		if err != nil {
			return nil, catchupOut{}, fmt.Errorf("target: %w", err)
		}
		for _, sub := range subs {
			if sub.Slot != "" {
				slots = append(slots, sub.Slot)
			}
		}
		if len(slots) == 0 {
			return nil, catchupOut{}, fmt.Errorf("target has no subscription with a slot in this database; pass slots")
		}
	} else if err := s.connect(ctx); err != nil {
		return nil, catchupOut{}, err
	}

	// Outside a snapshot: every poll must see the slots as they are now.
	lsn, err := pgdb.CurrentWALLSN(ctx, s.source)
	if err != nil {
		return nil, catchupOut{}, fmt.Errorf("source: read the current WAL position (source must be the primary): %w", err)
	}
	out := catchupOut{TargetLSN: lsn}
	start := time.Now()
	deadline := start.Add(time.Duration(timeout) * time.Second)
	token := req.Params.GetProgressToken()
	for poll := 1; ; poll++ {
		positions, err := pgdb.SlotPositions(ctx, s.source, slots, lsn)
		if err != nil {
			return nil, catchupOut{}, fmt.Errorf("source: %w", err)
		}
		if len(positions) < len(slots) {
			have := map[string]bool{}
			for _, p := range positions {
				have[p.Name] = true
			}
			var missing []string
			for _, name := range slots {
				if !have[name] {
					missing = append(missing, name)
				}
			}
			return nil, catchupOut{}, fmt.Errorf("source has no replication slot %s", strings.Join(missing, ", "))
		}
		out.Slots = out.Slots[:0]
		out.CaughtUp = true
		for _, p := range positions {
			out.Slots = append(out.Slots, slotOut{p.Name, p.ConfirmedFlushLSN, p.CaughtUp})
			out.CaughtUp = out.CaughtUp && p.CaughtUp
		}
		out.WaitedSeconds = time.Since(start).Round(time.Millisecond).Seconds()
		if out.CaughtUp {
			return nil, out, nil
		}
		if !time.Now().Before(deadline) {
			out.Hint = "the slots did not confirm the position in time.  A subscriber that stays behind is usually stopped by an apply error " +
				"(a conflict) or a disabled subscription; check_prerequisites and the subscriber's server log say which"
			return nil, out, nil
		}
		if token != nil {
			req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
				ProgressToken: token, Progress: float64(poll),
				Message: fmt.Sprintf("waiting for %d slot(s) to confirm %s", len(slots), lsn),
			})
		}
		select {
		case <-ctx.Done():
			return nil, catchupOut{}, ctx.Err()
		case <-time.After(catchupPoll):
		}
	}
}

// ---- compare_sequences

type sequencesIn struct {
	IncludeEqual bool `json:"include_equal,omitempty" jsonschema:"also list the equal sequences"`
	Limit        int  `json:"limit,omitempty" jsonschema:"most sequences to list (default 100, at most 10000)"`
}

type sequenceOut struct {
	Schema          string `json:"schema"`
	Name            string `json:"name"`
	Status          string `json:"status" jsonschema:"equal, different, only_in_source, only_in_target or error"`
	Reason          string `json:"reason,omitempty"`
	SourceLastValue *int64 `json:"source_last_value,omitempty" jsonschema:"absent when never used or not readable"`
	TargetLastValue *int64 `json:"target_last_value,omitempty"`
}

type sequenceSummary struct {
	Sequences    int `json:"sequences"`
	Equal        int `json:"equal"`
	Different    int `json:"different"`
	OnlyInSource int `json:"only_in_source"`
	OnlyInTarget int `json:"only_in_target"`
	Errors       int `json:"errors"`
}

type sequencesOut struct {
	Summary   sequenceSummary `json:"summary"`
	Sequences []sequenceOut   `json:"sequences"`
	Truncated bool            `json:"truncated,omitempty"`
	Warnings  []string        `json:"warnings,omitempty"`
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

	type state struct {
		checksum string
		last     *int64
		err      error
	}
	read := func(cs *pgdb.Side, tag string) (map[[2]string]state, []pgdb.Candidate, error) {
		ok, err := cs.HasSequenceChecksums(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", tag, err)
		}
		if !ok {
			return nil, nil, fmt.Errorf("%s: extension %s has no pg_sequence_logical_checksum (needs %s or later)", tag, cs.ExtensionVersion, pgdb.SequenceMinExtension)
		}
		seqs, err := cs.Sequences(ctx, s.cfg.Scope)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", tag, err)
		}
		states := make(map[[2]string]state, len(seqs))
		for _, c := range seqs {
			var st state
			st.err = cs.Guard(ctx, func() error {
				sum, last, err := cs.SequenceState(ctx, c.OID)
				st.checksum = sum
				if last.Valid {
					v := last.Int64
					st.last = &v
				}
				return err
			})
			states[[2]string{c.Schema, c.Name}] = st
		}
		return states, seqs, nil
	}
	srcStates, srcSeqs, err := read(ss.source, "source")
	if err != nil {
		return nil, sequencesOut{}, err
	}
	tgtStates, tgtSeqs, err := read(ss.target, "target")
	if err != nil {
		return nil, sequencesOut{}, err
	}

	var all []sequenceOut
	for _, c := range srcSeqs {
		key := [2]string{c.Schema, c.Name}
		src := srcStates[key]
		o := sequenceOut{Schema: c.Schema, Name: c.Name, SourceLastValue: src.last}
		tgt, ok := tgtStates[key]
		switch {
		case !ok:
			o.Status = compare.OnlyInSource
		case src.err != nil:
			o.Status, o.Reason = compare.Error, "source: "+src.err.Error()
		case tgt.err != nil:
			o.Status, o.Reason = compare.Error, "target: "+tgt.err.Error()
		case src.checksum == tgt.checksum:
			o.Status = compare.Equal
		default:
			o.Status = compare.Different
		}
		if ok {
			o.TargetLastValue = tgt.last
		}
		all = append(all, o)
	}
	for _, c := range tgtSeqs {
		if _, ok := srcStates[[2]string{c.Schema, c.Name}]; !ok {
			all = append(all, sequenceOut{Schema: c.Schema, Name: c.Name, Status: compare.OnlyInTarget,
				TargetLastValue: tgtStates[[2]string{c.Schema, c.Name}].last})
		}
	}

	out := sequencesOut{Sequences: []sequenceOut{}, Warnings: ss.warnings}
	for _, o := range all {
		out.Summary.Sequences++
		switch o.Status {
		case compare.Equal:
			out.Summary.Equal++
		case compare.Different:
			out.Summary.Different++
		case compare.OnlyInSource:
			out.Summary.OnlyInSource++
		case compare.OnlyInTarget:
			out.Summary.OnlyInTarget++
		case compare.Error:
			out.Summary.Errors++
		}
	}
	slices.SortFunc(all, func(a, b sequenceOut) int {
		if c := strings.Compare(a.Schema, b.Schema); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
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
