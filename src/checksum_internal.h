/*-------------------------------------------------------------------------
 *
 * checksum_internal.h
 *    Core definitions shared by every checksum module: algorithms,
 *    accumulators, database scan items and backend helpers.  Each module's
 *    interface is in its own header (checksum_hash.h, checksum_types.h,
 *    checksum_validation.h, checksum_tuple.h, checksum_parallel.h,
 *    checksum_scan.h, checksum_relation.h, checksum_database.h,
 *    checksum_progress.h).
 *
 *-------------------------------------------------------------------------
 */
#ifndef PG_INTEGRITY_CHECKSUMS_INTERNAL_H
#define PG_INTEGRITY_CHECKSUMS_INTERNAL_H

#include "postgres.h"
#include "pg_integrity_checksums.h"

#include "access/htup_details.h"
#include "access/xact.h"
#include "catalog/index.h"
#include "executor/executor.h"
#include "executor/tuptable.h"
#include "nodes/execnodes.h"
#include "port/atomics.h"
#include "port/pg_bswap.h"
#include "port/pg_crc32c.h"
#include "storage/bufmgr.h"
#include "storage/dsm.h"
#include "storage/shm_toc.h"
#include "utils/rel.h"
#include "utils/snapmgr.h"
#include "utils/tuplestore.h"

/*
 * lnext() gained the list argument in PostgreSQL 13.  Keep the extension
 * buildable on PostgreSQL 12.
 */
#if PG_VERSION_NUM < 130000
#define lnext_compat(list, cell) lnext(cell)
#else
#define lnext_compat(list, cell) lnext(list, cell)
#endif

/* Extension entry point (declared to keep -Wmissing-prototypes quiet). */
extern void _PG_init(void);

/* GUC: fail instead of skipping an unsupported relation. */
extern bool pg_integrity_checksums_strict;

/*
 * ChecksumAlgo - hash algorithm selected by the SQL "algo" argument
 *
 * The algorithm hashes bytes: values, tuples, pages, and the order-dependent
 * combination of a value's parts.  The order-independent aggregation of rows
 * or pages and the final mixing steps only depend on the digest width, so
 * they are shared by every algorithm of the same width (see
 * checksum_algo_is32()).
 *
 * The numeric values are part of the shared-memory state layout only; they
 * are never exposed in SQL.
 */
typedef enum ChecksumAlgo
{
    CHECKSUM_ALGO_FNV32 = 0,
    CHECKSUM_ALGO_FNV64 = 1,
    CHECKSUM_ALGO_CRC32C = 2,
    CHECKSUM_ALGO_XXH3 = 3
} ChecksumAlgo;

/* Number of ChecksumAlgo values (array sizes). */
#define CHECKSUM_ALGO_COUNT 4

/*
 * checksum_algo_is32 - does the algorithm produce a 32-bit digest?
 *
 * 32-bit algorithms share the 32-bit aggregations (CHECKSUM_AGG_XOR32,
 * CHECKSUM_AGG_SUM32), 64-bit ones the 64-bit variants.
 */
static inline bool
checksum_algo_is32(ChecksumAlgo algo)
{
    return algo == CHECKSUM_ALGO_FNV32 || algo == CHECKSUM_ALGO_CRC32C;
}

/* checksum_algo_len - digest length in bytes (the bytea the SQL API returns) */
static inline int
checksum_algo_len(ChecksumAlgo algo)
{
    return checksum_algo_is32(algo) ? 4 : 8;
}

/*
 * checksum_algo_basis - the starting state of an order-dependent hash
 *
 * The FNV offset basis of the algorithm's width.  For the other algorithms
 * it is just a fixed seed.
 */
static inline uint64
checksum_algo_basis(ChecksumAlgo algo)
{
    return checksum_algo_is32(algo) ? FNV_BASIS_32 : FNV_BASIS_64;
}

/*
 * ChecksumAggKind - how a ChecksumAggregate folds hashes and finalizes
 *
 * Physical checksums mix each hash and XOR it in (XOR32, XOR64); logical
 * checksums add the mixed hashes, which keeps duplicate rows from cancelling
 * out (SUM32, SUM64).  The width is that of the algorithm, except for the
 * physical database checksum, which is always aggregated in 64 bits.
 */
typedef enum ChecksumAggKind
{
    CHECKSUM_AGG_XOR32,
    CHECKSUM_AGG_XOR64,
    CHECKSUM_AGG_SUM32,
    CHECKSUM_AGG_SUM64
} ChecksumAggKind;

/*
 * ChecksumAggregate - order-independent aggregate of item hashes
 *
 * "state" is the XOR (XOR kinds, only the low 32 bits for XOR32) or the sum
 * (SUM kinds) of the mixed hashes; the count distinguishes an empty scan
 * from a non-empty one.  Because the result depends neither on the order of
 * the items nor on how they are split, the (state, count) pairs of parallel
 * participants are merged with checksum_agg_merge().  See checksum_hash.h.
 */
typedef struct ChecksumAggregate
{
    ChecksumAggKind kind;
    uint64      state;
    uint64      count;
} ChecksumAggregate;

/*
 * ChecksumTaskType - identifies which checksum a parallel scan computes
 */
typedef enum ChecksumTaskType
{
    CHECKSUM_TASK_TABLE_PHYSICAL = 1,
    CHECKSUM_TASK_TABLE_LOGICAL,
    CHECKSUM_TASK_INDEX_PHYSICAL,
    CHECKSUM_TASK_INDEX_LOGICAL,
    CHECKSUM_TASK_DATABASE_PHYSICAL,
    CHECKSUM_TASK_DATABASE_LOGICAL,
    CHECKSUM_TASK_TABLE_BUCKETS
} ChecksumTaskType;

/*
 * ChecksumRelationItem - a single relation processed during a database scan
 */
typedef struct ChecksumRelationItem
{
    Oid         reloid;
    char        relkind;

    /*
     * Number of items, starting with this one, that are computed together:
     * a logical database checksum hashes a table and the indexes on it in a
     * single pass over the heap.  1 for an item processed on its own, 0 for
     * an index that the head of its group (the table) covers.
     */
    uint32      group_size;

    /*
     * Outcome for this relation, filled in by whichever participant computes
     * it (each item is computed by exactly one participant, so parallel
     * workers write their items in shared memory without locking).  The
     * per-relation set-returning functions report these; the aggregate
     * functions ignore them.  checksum is the relation's own checksum, the
     * value pg_table_* / pg_index_* return for it, before the database
     * aggregate folds in the relation identity.
     */
    uint8       status;         /* CHECKSUM_REL_* */
    int         sqlerrcode;     /* CHECKSUM_REL_ERROR: the caught error */
    uint64      checksum;       /* CHECKSUM_REL_OK: the relation checksum */
} ChecksumRelationItem;

/* ChecksumRelationItem.status */
#define CHECKSUM_REL_PENDING        0   /* not computed (dropped meanwhile) */
#define CHECKSUM_REL_OK             1
#define CHECKSUM_REL_INVALID_INDEX  2   /* skipped: invalid index */
#define CHECKSUM_REL_UNSUPPORTED    3   /* skipped: no checksum in this mode */
#define CHECKSUM_REL_ERROR          4   /* skipped: error (non-strict mode) */

/* Parallel execution and shared scan configuration. */
extern int pg_integrity_checksums_worker_count(void);
extern int pg_integrity_checksums_worker_count_for(Relation rel);
extern Snapshot pg_integrity_checksums_get_snapshot(void);
extern Tuplestorestate *pg_integrity_checksums_begin_srf(FunctionCallInfo fcinfo,
                                                         TupleDesc *resultdesc);

/*
 * ChecksumOwnerContext - saved security state while running as a table owner
 *
 * Index expressions and partial-index predicates are user code.  They are
 * evaluated as the owner of the table, in a security-restricted operation,
 * exactly as REINDEX, ANALYZE and amcheck do; see
 * pg_integrity_checksums_switch_to_owner().
 */
typedef struct ChecksumOwnerContext
{
    Oid         save_userid;
    int         save_sec_context;
    int         save_nestlevel;
} ChecksumOwnerContext;

extern void pg_integrity_checksums_switch_to_owner(Oid relid,
                                                   ChecksumOwnerContext *ctx);
extern void pg_integrity_checksums_restore_user(ChecksumOwnerContext *ctx);


#endif /* PG_INTEGRITY_CHECKSUMS_INTERNAL_H */
