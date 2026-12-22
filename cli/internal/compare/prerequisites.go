package compare

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
)

// Severities of a Finding.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
	SeverityInfo    = "info"
)

// Finding is one result of CheckPrerequisites.
type Finding struct {
	Severity string `json:"severity" jsonschema:"error: table checksums will differ although the data may not, or the comparison cannot run; warning: they may; info"`
	Check    string `json:"check"`
	Message  string `json:"message"`
}

// SideState describes one database of CheckPrerequisites.
type SideState struct {
	SideInfo
	ServerEncoding string `json:"server_encoding"`
	InRecovery     bool   `json:"in_recovery" jsonschema:"the server is a standby"`
}

// SubscriptionState describes one subscription of the target database.
type SubscriptionState struct {
	Name         string   `json:"name"`
	Enabled      bool     `json:"enabled"`
	Slot         string   `json:"slot,omitempty"`
	Publications []string `json:"publications"`
	NotReady     []string `json:"not_ready,omitempty" jsonschema:"tables (and sequences, PostgreSQL 19) whose initial copy is not done, with their state"`
}

// Prerequisites is the result of CheckPrerequisites.
type Prerequisites struct {
	OK            bool                `json:"ok" jsonschema:"no finding of severity error"`
	Source        SideState           `json:"source"`
	Target        SideState           `json:"target"`
	Subscriptions []SubscriptionState `json:"subscriptions" jsonschema:"subscriptions of the target database"`
	Findings      []Finding           `json:"findings"`
}

// maxListed caps the table names quoted in one finding.
const maxListed = 20

func names(tables []pgdb.ReplicatedTable) []string {
	var out []string
	for _, t := range tables {
		out = append(out, t.String())
	}
	return out
}

func listed(tables []pgdb.ReplicatedTable) string {
	names := names(tables)
	if len(names) <= maxListed {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:maxListed], ", ") + fmt.Sprintf(" and %d more", len(names)-maxListed)
}

// CheckPrerequisites checks what makes equal data compare as different:
// extension versions, server encodings and, when target is a logical
// replication subscriber, the state of its subscriptions and what the
// publications on source send.  What concerns only tables outside the scope is
// a warning, and so is a catalog that cannot be read.
func CheckPrerequisites(ctx context.Context, source, target *pgdb.Side, scope baseline.Scope) (Prerequisites, error) {
	out := Prerequisites{Subscriptions: []SubscriptionState{}, Findings: []Finding{}}
	if err := checkSides(ctx, source, target, &out); err != nil {
		return Prerequisites{}, err
	}
	checkReplication(ctx, source, target, scope, &out)
	out.OK = true
	for _, f := range out.Findings {
		if f.Severity == SeverityError {
			out.OK = false
		}
	}
	return out, nil
}

func (p *Prerequisites) add(severity, check, format string, args ...any) {
	p.Findings = append(p.Findings, Finding{severity, check, fmt.Sprintf(format, args...)})
}

// addTables adds an error for the tables in the scope and a warning for the
// others.  The format takes the name of the subscription or publication and
// the tables.
func (p *Prerequisites) addTables(scope baseline.Scope, check, format, name string, tables []pgdb.ReplicatedTable) {
	var in, out []pgdb.ReplicatedTable
	for _, t := range tables {
		if t.InScope(scope) {
			in = append(in, t)
		} else {
			out = append(out, t)
		}
	}
	if len(in) > 0 {
		p.add(SeverityError, check, format, name, listed(in))
	}
	if len(out) > 0 {
		p.add(SeverityWarning, check, format+" (outside the scope of the comparison)", name, listed(out))
	}
}

// outOfScope reports whether tables are known and none is in the scope.
func outOfScope(tables []pgdb.ReplicatedTable, scope baseline.Scope) bool {
	return len(tables) > 0 && !slices.ContainsFunc(tables, func(t pgdb.ReplicatedTable) bool { return t.InScope(scope) })
}

// extensionVersionsDiffer is a warning of Run and of CheckPrerequisites, in the
// same words so that a report of both has it once.
const extensionVersionsDiffer = "source has extension %s, target %s.  Releases that changed checksum values (see the upgrading notes) make equal rows differ; use the same version on both sides"

func checkSides(ctx context.Context, source, target *pgdb.Side, out *Prerequisites) error {
	for _, side := range []struct {
		db  *pgdb.Side
		out *SideState
		tag string
	}{{source, &out.Source, "source"}, {target, &out.Target, "target"}} {
		var err error
		side.out.SideInfo = SideInfo{Database: side.db.Database, ExtensionVersion: side.db.ExtensionVersion, PostgresVersion: side.db.PostgresVersion}
		if side.out.ServerEncoding, err = side.db.ServerEncoding(ctx); err != nil {
			return fmt.Errorf("%s: %w", side.tag, err)
		}
		if side.out.InRecovery, err = side.db.InRecovery(ctx); err != nil {
			return fmt.Errorf("%s: %w", side.tag, err)
		}
	}

	if out.Source.ExtensionVersion != out.Target.ExtensionVersion {
		out.add(SeverityWarning, "extension_version",
			extensionVersionsDiffer, out.Source.ExtensionVersion, out.Target.ExtensionVersion)
	}
	if out.Source.ServerEncoding != out.Target.ServerEncoding {
		out.add(SeverityError, "server_encoding",
			"source encoding %s, target %s.  Text is hashed as stored, so every table with text differs",
			out.Source.ServerEncoding, out.Target.ServerEncoding)
	}
	if out.Source.InRecovery {
		out.add(SeverityInfo, "source_standby", "source is a standby: waiting for a replica to catch up needs the primary as source")
	}
	return nil
}

func checkReplication(ctx context.Context, source, target *pgdb.Side, scope baseline.Scope, out *Prerequisites) {
	var subs []pgdb.Subscription
	if err := target.Guard(ctx, func() (err error) {
		subs, err = target.Subscriptions(ctx)
		return err
	}); err != nil {
		out.add(SeverityWarning, "subscriptions", "cannot read the subscriptions of target: %v", err)
		return
	}
	if len(subs) == 0 {
		out.add(SeverityInfo, "subscriptions",
			"target has no subscription in this database: it is not a logical replica, which is fine for a restored dump or a migration")
		return
	}

	var pubNames []string
	seen := map[string]bool{}
	for _, sub := range subs {
		out.Subscriptions = append(out.Subscriptions, SubscriptionState{sub.Name, sub.Enabled, sub.Slot, sub.Publications, names(sub.NotReady())})
		if !sub.Enabled {
			severity := SeverityError
			if outOfScope(sub.Tables, scope) {
				severity = SeverityWarning
			}
			out.add(severity, "subscription_disabled",
				"subscription %s is disabled, so target does not receive changes (an apply error with disable_on_error disables it; the server log says why)", sub.Name)
		}
		out.addTables(scope, "subscription_tables_not_ready",
			"subscription %s has relations whose initial copy is not done: %s", sub.Name, sub.NotReady())
		for _, p := range sub.Publications {
			if !seen[p] {
				seen[p] = true
				pubNames = append(pubNames, p)
			}
		}
	}
	out.add(SeverityInfo, "sequences",
		"logical replication does not keep sequences up to date: a comparison of sequences reports them as different unless they are synchronized "+
			"(on PostgreSQL 19 and later with a publication FOR ALL SEQUENCES and ALTER SUBSCRIPTION ... REFRESH SEQUENCES)")

	var pubs []pgdb.Publication
	if err := source.Guard(ctx, func() (err error) {
		pubs, err = source.Publications(ctx, pubNames)
		return err
	}); err != nil {
		out.add(SeverityWarning, "publications", "cannot read the publications on source: %v", err)
		return
	}
	found := map[string]bool{}
	for _, p := range pubs {
		found[p.Name] = true
		for _, op := range p.NotPublished {
			severity := SeverityError
			if op == "truncate" || outOfScope(p.Tables, scope) {
				severity = SeverityWarning
			}
			out.add(severity, "publication_operations",
				"publication %s does not publish %s, so such changes on source are not applied on target", p.Name, op)
		}
		out.addTables(scope, "publication_row_filter",
			"publication %s sends only the rows matching a filter of %s: their checksums differ by design", p.Name, p.RowFilters)
		out.addTables(scope, "publication_column_list",
			"publication %s sends only some columns of %s: their checksums differ by design", p.Name, p.ColumnLists)
	}
	for _, name := range pubNames {
		if !found[name] {
			out.add(SeverityWarning, "publication_missing",
				"publication %s of target's subscriptions is not in the source database: is source the publisher?", name)
		}
	}
}
