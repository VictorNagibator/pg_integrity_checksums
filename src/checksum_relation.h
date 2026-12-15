/*-------------------------------------------------------------------------
 *
 * checksum_relation.h
 *    Table, index and database checksums shared between modules
 *
 *-------------------------------------------------------------------------
 */
#ifndef PG_INTEGRITY_CHECKSUMS_RELATION_H
#define PG_INTEGRITY_CHECKSUMS_RELATION_H

#include "checksum_internal.h"
#include "checksum_scan.h"
#include "checksum_types.h"

/*
 * IndexLogicalScanState - executor state shared by a block range scan
 */
typedef struct IndexLogicalScanState
{
    Relation    idxRel;
    Relation    heapRel;
    IndexInfo  *indexInfo;
    EState     *estate;
    ExprContext *econtext;
    ExprState  *predicate;
    TupleTableSlot *slot;
    MemoryContext context;
    Snapshot    snapshot;
    BufferAccessStrategy bstrategy;
    Datum      *values;
    bool       *nulls;
    Oid        *inputtypid;
    int32      *inputtypmod;
    LogicalColumnHint *hints;   /* hashing hint per index column */
    int         nattrs;
} IndexLogicalScanState;

/* Index checksum implementations shared with the parallel scan. */
extern uint64 pg_index_physical_checksum_calc(Oid indexoid,
                                              bool check_privileges,
                                              ChecksumAlgo algo,
                                              bool *is_null);
extern uint64 pg_index_logical_checksum_calc(Oid indexoid,
                                             bool check_privileges,
                                             ChecksumAlgo algo,
                                             bool *is_null);
extern bool pg_index_definition_parallel_safe(Relation idxRel);
extern bool pg_index_oid_definition_parallel_safe(Oid indexoid);
extern bool pg_index_logical_scan_init(Oid indexoid, Snapshot snapshot,
                                       IndexLogicalScanState *scanstate);
extern void pg_index_logical_scan_blocks(IndexLogicalScanState *scanstate,
                                         ChecksumBlockSource *src,
                                         ChecksumAlgo algo,
                                         ChecksumLogicalAccum *acc32,
                                         ChecksumLogicalAccum64 *acc64);
extern void pg_index_logical_scan_end(IndexLogicalScanState *scanstate);
extern bool pg_index_logical_row_hash(IndexLogicalScanState *scanstate,
                                      HeapTuple tuple, ChecksumAlgo algo,
                                      uint64 *row_hash);

/* Database relation-range aggregation shared with the parallel scan. */
extern void compute_database_items(ChecksumRelationItem *items, uint32 start,
                                   uint32 end, bool physical, ChecksumAlgo algo,
                                   ChecksumAccum64 *acc,
                                   ChecksumLogicalAccum *logical_acc,
                                   ChecksumLogicalAccum64 *logical_acc64,
                                   uint32 *skipped);

/* Table checksum implementations shared with the database scan. */
/*
 * These return the value of the generic (algo) SQL function, as an integer;
 * 32-bit digests are zero-extended.
 */
extern uint64 pg_table_physical_checksum_calc(Oid reloid,
                                              bool include_header,
                                              bool check_privileges,
                                              ChecksumAlgo algo);
extern uint64 pg_table_logical_checksum_calc(Oid reloid,
                                             bool check_privileges,
                                             ChecksumAlgo algo,
                                             bool *is_null);

/*
 * Logical checksum of a sequence (checksum_sequence.c).  Sets *is_null for an
 * unlogged sequence on a standby, which has no state to read.
 */
extern uint64 pg_sequence_logical_checksum_calc(Oid seqoid, ChecksumAlgo algo,
                                                bool *is_null);

/* Partition helpers shared by table and index checksums. */
extern List *pg_integrity_checksums_leaf_indexes(Oid indexoid);
extern Oid pg_integrity_checksums_lock_index_table(Oid indexoid);

#endif /* PG_INTEGRITY_CHECKSUMS_RELATION_H */
