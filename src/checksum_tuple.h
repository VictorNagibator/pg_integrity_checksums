/*-------------------------------------------------------------------------
 *
 * checksum_tuple.h
 *    Tuple lookup and physical/logical tuple and row hashing
 *
 *-------------------------------------------------------------------------
 */
#ifndef PG_INTEGRITY_CHECKSUMS_TUPLE_H
#define PG_INTEGRITY_CHECKSUMS_TUPLE_H

#include "checksum_internal.h"
#include "checksum_types.h"

/*
 * Tuple lookup by TID for the tuple and cell functions.  The buffer must be
 * share-locked; corrupt structures raise an error.
 */
extern bool pg_integrity_checksums_fetch_visible_tuple(Relation rel,
                                                       Buffer buffer,
                                                       BlockNumber blkno,
                                                       OffsetNumber offnum,
                                                       HeapTuple tuple);

/* Tuple checksum cores, shared with the block scan and database modules. */
extern uint64 pg_tuple_physical_checksum_internal(Relation rel, Page page,
                                                  OffsetNumber offnum,
                                                  BlockNumber blkno,
                                                  bool include_header,
                                                  bool validate, ChecksumAlgo algo);
extern uint64 pg_tuple_logical_checksum_internal(Relation rel,
                                                 HeapTuple tuple, ChecksumAlgo algo);

/*
 * LogicalRowHasher - state for hashing many rows of one relation
 *
 * See logical_row_hasher_init().  Not shared between processes.
 */
typedef struct LogicalRowHasher
{
    TupleDesc   tupdesc;
    int         ncols;          /* number of live columns */
    int        *attidx;         /* 0-based attribute index of each live column */
    LogicalColumnHint *hints;   /* hashing hint per live column */
    Datum      *values;         /* the deformed row, natts long */
    bool       *nulls;
    MemoryContext rowcxt;       /* reset after every row */
    struct VirtualColumns *virtcols;    /* NULL without virtual columns */
} LogicalRowHasher;

extern void logical_row_hasher_init(LogicalRowHasher *hasher,
                                    Relation rel, TupleDesc order_desc);
extern void logical_row_hasher_limit_virtual(LogicalRowHasher *hasher,
                                             const bool *needed);
extern bool logical_columns_same_order(TupleDesc tupdesc, TupleDesc order_desc);
extern uint64 logical_row_hash(LogicalRowHasher *hasher, HeapTuple tuple,
                               ChecksumAlgo algo);
extern void logical_row_deform(LogicalRowHasher *hasher, HeapTuple tuple);
extern uint64 logical_row_hash_values(LogicalRowHasher *hasher,
                                      ChecksumAlgo algo);
extern void logical_row_hasher_free(LogicalRowHasher *hasher);

#endif /* PG_INTEGRITY_CHECKSUMS_TUPLE_H */
