package compare

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
)

// Sequence is the result for one sequence.
type Sequence struct {
	Schema          string `json:"schema"`
	Name            string `json:"name"`
	Status          string `json:"status" jsonschema:"equal, different, only_in_source, only_in_target or error"`
	Reason          string `json:"reason,omitempty"`
	SourceLastValue *int64 `json:"source_last_value,omitempty" jsonschema:"absent when never used or not readable"`
	TargetLastValue *int64 `json:"target_last_value,omitempty"`
}

// SequenceSummary counts sequences by status.
type SequenceSummary struct {
	Sequences    int `json:"sequences"`
	Equal        int `json:"equal"`
	Different    int `json:"different"`
	OnlyInSource int `json:"only_in_source"`
	OnlyInTarget int `json:"only_in_target"`
	Errors       int `json:"errors"`
}

// HasDifferences reports whether any sequence is not equal.
func (s SequenceSummary) HasDifferences() bool {
	return s.Equal != s.Sequences
}

type sequenceState struct {
	checksum string
	last     *int64
	err      error
}

func readSequences(ctx context.Context, side *pgdb.Side, scope baseline.Scope) (map[tableName]sequenceState, error) {
	ok, err := side.HasSequenceChecksums(ctx)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("extension %s has no pg_sequence_logical_checksum (needs %s or later)",
			side.ExtensionVersion, pgdb.SequenceMinExtension)
	}
	seqs, err := side.Sequences(ctx, scope)
	if err != nil {
		return nil, err
	}
	states := make(map[tableName]sequenceState, len(seqs))
	for _, c := range seqs {
		var st sequenceState
		st.err = side.Guard(ctx, func() error {
			sum, last, err := side.SequenceState(ctx, c.OID)
			st.checksum = sum
			if last.Valid {
				v := last.Int64
				st.last = &v
			}
			return err
		})
		states[tableName{c.Schema, c.Name}] = st
	}
	return states, nil
}

// Sequences compares the sequences of the scope by definition and state,
// sorted by schema and name.  It needs extension 2.9.0 on both sides.
func Sequences(ctx context.Context, source, target *pgdb.Side, scope baseline.Scope) ([]Sequence, SequenceSummary, error) {
	src, err := readSequences(ctx, source, scope)
	if err != nil {
		return nil, SequenceSummary{}, fmt.Errorf("source: %w", err)
	}
	tgt, err := readSequences(ctx, target, scope)
	if err != nil {
		return nil, SequenceSummary{}, fmt.Errorf("target: %w", err)
	}

	all := []Sequence{}
	for name, s := range src {
		o := Sequence{Schema: name.schema, Name: name.name, SourceLastValue: s.last}
		t, ok := tgt[name]
		switch {
		case !ok:
			o.Status = OnlyInSource
		case s.err != nil:
			o.Status, o.Reason = Error, "source: "+s.err.Error()
		case t.err != nil:
			o.Status, o.Reason = Error, "target: "+t.err.Error()
		case s.checksum == t.checksum:
			o.Status = Equal
		default:
			o.Status = Different
		}
		if ok {
			o.TargetLastValue = t.last
		}
		all = append(all, o)
	}
	for name, t := range tgt {
		if _, ok := src[name]; !ok {
			all = append(all, Sequence{Schema: name.schema, Name: name.name, Status: OnlyInTarget, TargetLastValue: t.last})
		}
	}
	slices.SortFunc(all, func(a, b Sequence) int {
		if c := strings.Compare(a.Schema, b.Schema); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})

	var sum SequenceSummary
	for _, o := range all {
		sum.Sequences++
		switch o.Status {
		case Equal:
			sum.Equal++
		case Different:
			sum.Different++
		case OnlyInSource:
			sum.OnlyInSource++
		case OnlyInTarget:
			sum.OnlyInTarget++
		case Error:
			sum.Errors++
		}
	}
	return all, sum, nil
}
