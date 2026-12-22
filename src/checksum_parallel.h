/*-------------------------------------------------------------------------
 *
 * checksum_parallel.h
 *    Dynamic shared-memory parallel checksum scans
 *
 *-------------------------------------------------------------------------
 */
#ifndef PG_INTEGRITY_CHECKSUMS_PARALLEL_H
#define PG_INTEGRITY_CHECKSUMS_PARALLEL_H

#include "checksum_internal.h"

/*
 * ChecksumWorkerResult - fixed-size result returned by each worker
 *
 * Each worker writes a single entry of this type into shared memory, so
 * no streaming or variable-sized shared memory is required: the state and
 * count of the worker's ChecksumAggregate, which the leader merges with
 * checksum_agg_merge().  skipped is the number of relations a database scan
 * had to skip.
 */
typedef struct ChecksumWorkerResult
{
    uint64      state;
    uint64      count;
    uint32      skipped;
} ChecksumWorkerResult;

/*
 * ChecksumParallelState - shared state for a parallel checksum scan
 *
 * This structure lives in dynamic shared memory and is used both by the
 * leader and by the parallel workers. nitems holds the number of items
 * (blocks for table/index scans, relations for database scans) and
 * next_item is the atomic counter used to claim work in a dynamic,
 * self-balancing fashion.
 */
typedef struct ChecksumParallelState
{
    ChecksumTaskType task_type;
    Oid         reloid;
    bool        include_header;
    ChecksumAlgo algo;
    ChecksumAggKind agg_kind;   /* kind of the participants' aggregates */
    uint32      nitems;
    uint32      block_chunk;    /* blocks per claim, block scans only */
    uint32      snapshot_size;
    pg_atomic_uint32 next_item;
    pg_atomic_uint32 nparticipants;     /* those with work left */

    /* CHECKSUM_TASK_TABLE_BUCKETS only */
    uint32      nbuckets;       /* number of key hash buckets */
    int         nkeys;          /* key columns, 0 for the whole row */
    int         ncolumns;       /* hashed columns, 0 for all of them */
    uint32      blocks_per_range;   /* > 0: buckets are ranges of blocks */
    bool        rows;           /* rows of the wanted buckets, not sums */
    bool        has_wanted;     /* rows: CHECKSUM_KEY_WANTED is present */
} ChecksumParallelState;

/* Keys for the shm_toc used by the parallel scan. */
#define CHECKSUM_KEY_STATE       0
#define CHECKSUM_KEY_SNAPSHOT    1
#define CHECKSUM_KEY_RESULTS     2
#define CHECKSUM_KEY_ITEMS       3
#define CHECKSUM_KEY_KEYNAMES    4  /* bucket scan: NUL-separated names of
                                     * the key columns, then of the hashed */
#define CHECKSUM_KEY_BUCKETS     5  /* bucket scan: pg_atomic_uint64[2 * nbuckets] */
#define CHECKSUM_KEY_WANTED      6  /* row scan: bool[nbuckets] */
#define CHECKSUM_KEY_STS         7  /* row scan: SharedTuplestore */
#define CHECKSUM_KEY_FILESET     8  /* row scan: SharedFileSet */

/*
 * Blocks claimed per atomic fetch during a parallel scan: at least
 * PG_INTEGRITY_CHECKSUMS_BLOCK_CHUNK, and for large relations enough that
 * there are about PG_INTEGRITY_CHECKSUMS_NCHUNKS claims, as in a parallel
 * sequential scan; see pg_integrity_checksums_block_chunk().  Fewer when the
 * scan also reads many TOAST blocks for each heap block.
 */
#define PG_INTEGRITY_CHECKSUMS_BLOCK_CHUNK 64
#define PG_INTEGRITY_CHECKSUMS_MAX_BLOCK_CHUNK 8192
#define PG_INTEGRITY_CHECKSUMS_NCHUNKS 2048

/* Parallel worker entry point (must be a globally visible symbol). */
PGDLLEXPORT void
pg_integrity_checksums_parallel_worker_main(dsm_segment *seg, shm_toc *toc);

extern void pg_integrity_checksums_parallel_scan_blocks(ChecksumTaskType task_type,
                                                        Oid reloid,
                                                        bool include_header,
                                                        uint32 nblocks,
                                                        int workers, ChecksumAlgo algo,
                                                        ChecksumAggregate *agg);
extern uint32 pg_integrity_checksums_block_chunk(BlockNumber nblocks,
                                                 BlockNumber toast_blocks);
extern int  pg_integrity_checksums_cap_workers(int workers, BlockNumber nblocks,
                                               BlockNumber toast_blocks);
extern bool pg_integrity_checksums_parallel_consume(ChecksumParallelState *state,
                                                   uint32 chunk,
                                                   uint32 *start, uint32 *end);
/*
 * A parallel scan of one heap relation for checksum_diff.c: key buckets,
 * block ranges (blocks_per_range > 0, nbuckets ranges) or the rows of the
 * wanted key buckets (rows).  Bucket sums are merged into aggs (nbuckets
 * logical aggregates); rows are handed to row_cb, in no particular order.
 */
typedef struct ChecksumDiffParallelScan
{
    Oid         reloid;
    uint32      nblocks;
    uint32      toast_blocks;   /* see pg_integrity_checksums_block_chunk() */
    int         workers;
    ChecksumAlgo algo;
    uint32      nbuckets;
    int         nkeys;
    char      **keynames;
    int         ncolumns;
    char      **columns;
    uint32      blocks_per_range;
    bool        rows;
    const bool *wanted;         /* rows: NULL for every bucket */
    ChecksumAggregate *aggs;
    void        (*row_cb) (void *record, void *arg);
    void       *row_arg;
} ChecksumDiffParallelScan;

extern void pg_integrity_checksums_parallel_scan_diff(const ChecksumDiffParallelScan *scan,
                                                      Snapshot snapshot);

/* checksum_diff.c: one participant's share of a parallel diff scan */
struct SharedTuplestoreAccessor;
extern void pg_table_bucket_parallel_task(ChecksumParallelState *pstate,
                                          char **keynames, char **columns,
                                          pg_atomic_uint64 *shared,
                                          const bool *wanted,
                                          struct SharedTuplestoreAccessor *rows,
                                          Snapshot snapshot);
extern void pg_integrity_checksums_parallel_scan_database(bool physical,
                                                           ChecksumRelationItem *items,
                                                           uint32 nitems,
                                                           int workers, ChecksumAlgo algo,
                                                           ChecksumAggregate *agg,
                                                           uint32 *skipped);

#endif /* PG_INTEGRITY_CHECKSUMS_PARALLEL_H */
