package pgdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
)

// This file holds the catalog queries the mcp command uses to check that a
// comparison can succeed (logical replication state, encodings) and to
// compare sequences.

// ServerEncoding returns the server encoding of the side.
func (s *Side) ServerEncoding(ctx context.Context) (string, error) {
	var enc string
	err := s.tx.QueryRowContext(ctx, "SELECT pg_catalog.current_setting('server_encoding')").Scan(&enc)
	return enc, err
}

// InRecovery reports whether the side is a standby.
func (s *Side) InRecovery(ctx context.Context) (bool, error) {
	var r bool
	err := s.tx.QueryRowContext(ctx, "SELECT pg_catalog.pg_is_in_recovery()").Scan(&r)
	return r, err
}

// Subscription is a logical replication subscription of the current
// database.
type Subscription struct {
	Name         string
	Enabled      bool
	Slot         string // empty when the subscription has no slot
	Publications []string
	// NotReady lists the tables whose initial copy or synchronization is
	// not done, as "schema.table (state)".
	NotReady []string
}

// Subscriptions lists the subscriptions of the current database.  The
// columns read are visible to every role (only subconninfo is not).
func (s *Side) Subscriptions(ctx context.Context) ([]Subscription, error) {
	rows, err := s.tx.QueryContext(ctx,
		"SELECT s.oid::bigint, s.subname, s.subenabled, COALESCE(s.subslotname::text, ''), "+
			"pg_catalog.array_to_json(s.subpublications)::text "+
			"FROM pg_catalog.pg_subscription s "+
			"WHERE s.subdbid = (SELECT oid FROM pg_catalog.pg_database WHERE datname = pg_catalog.current_database()) "+
			"ORDER BY s.subname")
	if err != nil {
		return nil, fmt.Errorf("read subscriptions: %w", err)
	}
	type sub struct {
		oid int64
		Subscription
	}
	var subs []sub
	for rows.Next() {
		var x sub
		var pubs string
		if err := rows.Scan(&x.oid, &x.Name, &x.Enabled, &x.Slot, &pubs); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal([]byte(pubs), &x.Publications); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read publications of subscription %s: %w", x.Name, err)
		}
		subs = append(subs, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Subscription, 0, len(subs))
	for _, x := range subs {
		nr, err := s.tx.QueryContext(ctx,
			"SELECT n.nspname || '.' || c.relname || ' (' || sr.srsubstate::text || ')' "+
				"FROM pg_catalog.pg_subscription_rel sr "+
				"JOIN pg_catalog.pg_class c ON c.oid = sr.srrelid "+
				"JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace "+
				"WHERE sr.srsubid = $1::oid AND sr.srsubstate <> 'r' ORDER BY 1", x.oid)
		if err != nil {
			return nil, fmt.Errorf("read tables of subscription %s: %w", x.Name, err)
		}
		for nr.Next() {
			var t string
			if err := nr.Scan(&t); err != nil {
				nr.Close()
				return nil, err
			}
			x.NotReady = append(x.NotReady, t)
		}
		nr.Close()
		if err := nr.Err(); err != nil {
			return nil, err
		}
		out = append(out, x.Subscription)
	}
	return out, nil
}

// Publication describes what a publication of the source sends.
type Publication struct {
	Name string
	// Missing operations: insert, update, delete or truncate.
	NotPublished []string
	// Tables published with a row filter or a column list (PostgreSQL 15
	// and later), as "schema.table".
	RowFilters  []string
	ColumnLists []string
}

// Publications reads the named publications; names not found are left out.
func (s *Side) Publications(ctx context.Context, names []string) ([]Publication, error) {
	if len(names) == 0 {
		return nil, nil
	}
	rows, err := s.tx.QueryContext(ctx,
		"SELECT oid::bigint, pubname, pubinsert, pubupdate, pubdelete, pubtruncate "+
			"FROM pg_catalog.pg_publication WHERE pubname = ANY($1::text[]) ORDER BY pubname",
		keyArray(names))
	if err != nil {
		return nil, fmt.Errorf("read publications: %w", err)
	}
	type pub struct {
		oid int64
		Publication
	}
	var pubs []pub
	for rows.Next() {
		var p pub
		var ins, upd, del, trunc bool
		if err := rows.Scan(&p.oid, &p.Name, &ins, &upd, &del, &trunc); err != nil {
			rows.Close()
			return nil, err
		}
		for _, op := range []struct {
			name string
			on   bool
		}{{"insert", ins}, {"update", upd}, {"delete", del}, {"truncate", trunc}} {
			if !op.on {
				p.NotPublished = append(p.NotPublished, op.name)
			}
		}
		pubs = append(pubs, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Publication, 0, len(pubs))
	for _, p := range pubs {
		if s.PostgresVersion >= 150000 {
			if p.RowFilters, err = s.publishedTables(ctx, p.oid, "pr.prqual IS NOT NULL"); err != nil {
				return nil, err
			}
			if p.ColumnLists, err = s.publishedTables(ctx, p.oid, "pr.prattrs IS NOT NULL"); err != nil {
				return nil, err
			}
		}
		out = append(out, p.Publication)
	}
	return out, nil
}

func (s *Side) publishedTables(ctx context.Context, pubOID int64, cond string) ([]string, error) {
	rows, err := s.tx.QueryContext(ctx,
		"SELECT n.nspname || '.' || c.relname FROM pg_catalog.pg_publication_rel pr "+
			"JOIN pg_catalog.pg_class c ON c.oid = pr.prrelid "+
			"JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace "+
			"WHERE pr.prpubid = $1::oid AND "+cond+" ORDER BY 1", pubOID)
	if err != nil {
		return nil, fmt.Errorf("read published tables: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// HasSequenceChecksums reports whether the extension has
// pg_sequence_logical_checksum (2.9.0 and later).
func (s *Side) HasSequenceChecksums(ctx context.Context) (bool, error) {
	var ok bool
	err := s.tx.QueryRowContext(ctx,
		"SELECT pg_catalog.to_regprocedure(pg_catalog.quote_ident($1) || '.pg_sequence_logical_checksum(regclass,text)') IS NOT NULL",
		s.extSchema).Scan(&ok)
	return ok, err
}

// Sequences lists the sequences of the scope, sorted by schema and name.
// A sequence owned by a table column follows the table filters.
func (s *Side) Sequences(ctx context.Context, scope baseline.Scope) ([]Candidate, error) {
	scope.IncludeIndexes = false
	scope.IncludeSequences = true
	candidates, err := Discover(ctx, s.tx, scope)
	if err != nil {
		return nil, err
	}
	out := candidates[:0]
	for _, c := range candidates {
		if c.Kind == baseline.ObjectSequence {
			out = append(out, c)
		}
	}
	return out, nil
}

// SequenceState returns the logical checksum of a sequence (fnv64, hex) and
// its last value, which is unknown (not valid) when the sequence was never
// used or the role may not read it.
func (s *Side) SequenceState(ctx context.Context, oid int64) (checksum string, lastValue sql.NullInt64, err error) {
	var sum sql.NullString
	err = s.tx.QueryRowContext(ctx,
		"SELECT pg_catalog.encode("+quoteIdent(s.extSchema)+".pg_sequence_logical_checksum($1::oid::regclass, $2), 'hex'), "+
			"(SELECT q.last_value FROM pg_catalog.pg_sequences q "+
			" JOIN pg_catalog.pg_class c ON c.relname = q.sequencename "+
			" JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace AND n.nspname = q.schemaname "+
			" WHERE c.oid = $1::oid)",
		oid, compareHash).Scan(&sum, &lastValue)
	if err == nil && !sum.Valid {
		err = errors.New("the sequence has no checksum (an unlogged sequence has no state on a standby)")
	}
	return sum.String, lastValue, err
}

// CurrentWALLSN returns pg_current_wal_lsn() of a primary.
func CurrentWALLSN(ctx context.Context, q Querier) (string, error) {
	rows, err := q.QueryContext(ctx, "SELECT pg_catalog.pg_current_wal_lsn()::text")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var lsn string
	if rows.Next() {
		err = rows.Scan(&lsn)
	}
	if err == nil {
		err = rows.Err()
	}
	return lsn, err
}

// SlotPosition is the confirmed position of a replication slot.
type SlotPosition struct {
	Name              string
	ConfirmedFlushLSN string // empty when the slot has none (a physical slot)
	CaughtUp          bool   // confirmed_flush_lsn >= the LSN asked about
}

// SlotPositions reads the named slots and compares their confirmed_flush_lsn
// with lsn.  Slots not found are left out.
func SlotPositions(ctx context.Context, q Querier, names []string, lsn string) ([]SlotPosition, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT slot_name::text, COALESCE(confirmed_flush_lsn::text, ''), "+
			"COALESCE(confirmed_flush_lsn >= $2::pg_lsn, false) "+
			"FROM pg_catalog.pg_replication_slots WHERE slot_name = ANY($1::text[]) ORDER BY 1",
		keyArray(names), lsn)
	if err != nil {
		return nil, fmt.Errorf("read replication slots: %w", err)
	}
	defer rows.Close()
	var out []SlotPosition
	for rows.Next() {
		var p SlotPosition
		if err := rows.Scan(&p.Name, &p.ConfirmedFlushLSN, &p.CaughtUp); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
