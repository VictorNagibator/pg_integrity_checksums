/*-------------------------------------------------------------------------
 *
 * checksum_database_group.c
 *    Database checksums: a table and its indexes in one logical heap pass
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"
#include "fmgr.h"
#include "access/genam.h"
#include "access/heapam.h"
#include "access/parallel.h"
#include "catalog/index.h"
#include "catalog/namespace.h"
#include "catalog/pg_namespace.h"
#include "catalog/pg_class.h"
#include "catalog/pg_index.h"
#include "catalog/pg_type.h"
#include "funcapi.h"
#include "miscadmin.h"
#include "storage/lmgr.h"
#include "utils/array.h"
#include "utils/builtins.h"
#include "utils/lsyscache.h"
#include "utils/rel.h"
#include "utils/syscache.h"
#include "utils/tuplestore.h"

#include "checksum_internal.h"
#include "checksum_hash.h"
#include "checksum_validation.h"
#include "checksum_tuple.h"
#include "checksum_scan.h"
#include "checksum_relation.h"
#include "checksum_database.h"

/*-------------------------------------------------------------------------
 * Logical table groups: one heap pass for a table and its indexes
 *-------------------------------------------------------------------------
 */

/*
 * LogicalGroupState - visitor state of a grouped logical heap pass
 *
 * accs[0] belongs to the table, accs[1..nindexes] to its indexes.  The
 * 64-bit accumulator layout is used for both algorithms: the 32-bit logical
 * accumulator has the same (sum, count) fields and is filled the same way.
 */
typedef struct LogicalGroupState
{
    ChecksumAlgo algo;
    LogicalRowHasher hasher;
    int         nindexes;
    IndexLogicalScanState *indexes;
    bool       *index_valid;
    ChecksumLogicalAccum64 *accs;
} LogicalGroupState;

static inline void
group_accum_add(ChecksumLogicalAccum64 *acc, uint64 h, ChecksumAlgo algo)
{
    if (checksum_algo_is32(algo))
        acc->sum += hash_mix64((uint64) (uint32) h);
    else
        acc->sum += hash_mix64(h);
    acc->count++;
}

static uint64
group_accum_finalize(ChecksumLogicalAccum64 *acc, ChecksumAlgo algo)
{
    if (checksum_algo_is32(algo))
    {
        ChecksumLogicalAccum acc32 = {acc->sum, acc->count};

        return (uint64) logical_accum_finalize(&acc32);
    }

    return logical_accum_finalize64(acc);
}

static void
logical_group_visitor(Relation rel, Page page, BlockNumber blkno,
                      OffsetNumber offnum, HeapTuple tuple, void *arg)
{
    LogicalGroupState *state = (LogicalGroupState *) arg;
    int         i;

    group_accum_add(&state->accs[0],
                    logical_row_hash(&state->hasher, tuple, state->algo),
                    state->algo);

    for (i = 0; i < state->nindexes; i++)
    {
        uint64      row_hash;

        if (state->index_valid[i] &&
            pg_index_logical_row_hash(&state->indexes[i], tuple, state->algo,
                                      &row_hash))
            group_accum_add(&state->accs[i + 1], row_hash, state->algo);
    }
}

/*
 * compute_logical_group - logical checksums of a table and its indexes
 *
 * items[0] is the table and items[1..n-1] are indexes on it.  The visible
 * heap tuples are read once; every tuple is hashed as a table row and, for
 * each index, as that index's entry.  The per-relation results are exactly
 * those of pg_table_logical_checksum_calc() and
 * pg_index_logical_checksum_calc() with the same snapshot: the same tuples
 * are visited, and the order in which they are accumulated does not matter.
 *
 * results[i] receives the checksum of items[i]; skip[i] is set for an index
 * that has no logical checksum (invalid, not ready, ...).
 */
static void
compute_logical_group(ChecksumRelationItem *items, int n, ChecksumAlgo algo,
                      uint64 *results, bool *skip)
{
    LogicalGroupState state;
    Relation    rel;
    Snapshot    snapshot = pg_integrity_checksums_get_snapshot();
    BufferAccessStrategy bstrategy;
    ChecksumBlockSource src;
    BlockNumber nblocks;
    ChecksumOwnerContext owner_ctx;
    int         i;

    rel = relation_open(items[0].reloid, AccessShareLock);

    /* SELECT on the table covers its indexes; see compute_database_item(). */
    if (!superuser())
        pg_integrity_checksums_require_select(items[0].reloid);

    pg_integrity_checksums_check_relation_kind(rel, true, true);

    /*
     * The indexes of the group evaluate their expressions and predicates,
     * which are user code: run the whole pass as the owner of the table, as
     * pg_index_logical_checksum_calc() does for a single index.
     */
    pg_integrity_checksums_switch_to_owner(items[0].reloid, &owner_ctx);

    state.algo = algo;
    state.nindexes = n - 1;
    state.indexes = palloc0(sizeof(IndexLogicalScanState) * state.nindexes);
    state.index_valid = palloc0(sizeof(bool) * state.nindexes);
    state.accs = palloc0(sizeof(ChecksumLogicalAccum64) * n);
    logical_row_hasher_init(&state.hasher, RelationGetDescr(rel), NULL);

    skip[0] = false;
    for (i = 0; i < state.nindexes; i++)
    {
        state.index_valid[i] = pg_index_logical_scan_init(items[i + 1].reloid,
                                                          snapshot,
                                                          &state.indexes[i]);
        skip[i + 1] = !state.index_valid[i];
    }

    nblocks = RelationGetNumberOfBlocks(rel);
    bstrategy = GetAccessStrategy(BAS_BULKREAD);
    checksum_block_source_range(&src, 0, nblocks);
    scan_visible_tuples(rel, &src, snapshot, bstrategy, false,
                        logical_group_visitor, &state);
    FreeAccessStrategy(bstrategy);

    for (i = 0; i < n; i++)
        results[i] = skip[i] ? 0 : group_accum_finalize(&state.accs[i], algo);

    for (i = 0; i < state.nindexes; i++)
    {
        if (state.index_valid[i])
            pg_index_logical_scan_end(&state.indexes[i]);
    }
    logical_row_hasher_free(&state.hasher);
    pfree(state.indexes);
    pfree(state.index_valid);
    pfree(state.accs);

    pg_integrity_checksums_restore_user(&owner_ctx);

    relation_close(rel, AccessShareLock);
}

/*
 * add_group_results - fold the results of compute_logical_group()
 */
static void
add_group_results(ChecksumRelationItem *items, int n, uint64 *results,
                  bool *skip, ChecksumLogicalAccum *logical_acc,
                  ChecksumLogicalAccum64 *logical_acc64, uint32 *skipped)
{
    int         i;

    for (i = 0; i < n; i++)
    {
        if (skip[i])
            handle_skipped_relation(&items[i], skipped);
        else
            add_relation_result(&items[i], results[i], NULL,
                                logical_acc, logical_acc64);
    }
}

/*
 * compute_database_group - logical database checksum of one table group
 *
 * The group runs in one internal subtransaction.  If it fails for any reason
 * other than a fatal error or a cancellation, the subtransaction is rolled
 * back and the relations are computed again one by one, so the outcome
 * (warnings, strict-mode errors naming the relation, skipped count) is that
 * of the per-relation scan.  Errors are rare, so the second pass costs
 * nothing in the normal case.
 */
static void
compute_database_group_locked(ChecksumRelationItem *items, int n,
                              ChecksumAlgo algo,
                              ChecksumLogicalAccum *logical_acc,
                              ChecksumLogicalAccum64 *logical_acc64,
                              uint32 *skipped)
{
    uint64     *results = palloc(sizeof(uint64) * n);
    bool       *skip = palloc(sizeof(bool) * n);
    MemoryContext oldcontext;
    ResourceOwner oldowner;
    bool        failed = false;
    int         i;

#if PG_VERSION_NUM < 170000
    /* No subtransactions in parallel mode; see compute_database_relation(). */
    if (IsInParallelMode())
    {
        compute_logical_group(items, n, algo, results, skip);
        add_group_results(items, n, results, skip, logical_acc,
                          logical_acc64, skipped);
        pfree(results);
        pfree(skip);
        return;
    }
#endif

    oldcontext = CurrentMemoryContext;
    oldowner = CurrentResourceOwner;

    BeginInternalSubTransaction(NULL);
    MemoryContextSwitchTo(oldcontext);

    PG_TRY();
    {
        compute_logical_group(items, n, algo, results, skip);

        ReleaseCurrentSubTransaction();
        MemoryContextSwitchTo(oldcontext);
        CurrentResourceOwner = oldowner;
    }
    PG_CATCH();
    {
        int         sqlerrcode = geterrcode();
        ErrorData  *edata;

        if (is_fatal_scan_error(sqlerrcode))
            PG_RE_THROW();

        MemoryContextSwitchTo(oldcontext);
        edata = CopyErrorData();
        FlushErrorState();

        RollbackAndReleaseCurrentSubTransaction();
        MemoryContextSwitchTo(oldcontext);
        CurrentResourceOwner = oldowner;

        /* A cancellation is not retried. */
        if (sqlerrcode == ERRCODE_QUERY_CANCELED)
            ReThrowError(edata);

        FreeErrorData(edata);
        failed = true;
    }
    PG_END_TRY();

    if (failed)
    {
        for (i = 0; i < n; i++)
            compute_database_relation(&items[i], false, algo, NULL,
                                      logical_acc, logical_acc64, skipped);
    }
    else
        add_group_results(items, n, results, skip, logical_acc,
                          logical_acc64, skipped);

    pfree(results);
    pfree(skip);
}

/*
 * compute_database_group - checksum a table and its indexes in one heap pass
 *
 * Dropping the table drops its indexes too.  An index dropped on its own
 * makes the group fail, and the per-relation retry skips it.  The lock is
 * released afterwards, as in compute_database_relation().
 */
void
compute_database_group(ChecksumRelationItem *items, int n, ChecksumAlgo algo,
                       ChecksumLogicalAccum *logical_acc,
                       ChecksumLogicalAccum64 *logical_acc64,
                       uint32 *skipped)
{
    if (!lock_relation_if_exists(items[0].reloid))
        return;

    compute_database_group_locked(items, n, algo, logical_acc, logical_acc64,
                                  skipped);

    UnlockRelationOid(items[0].reloid, AccessShareLock);
}

/*
 * GroupSortItem - sort key that puts every index right after its table
 */
typedef struct GroupSortItem
{
    ChecksumRelationItem item;
    Oid         group_oid;      /* the table: its own OID, or the index's table */
    bool        is_index;
} GroupSortItem;

static int
group_sort_cmp(const void *a, const void *b)
{
    const GroupSortItem *ga = (const GroupSortItem *) a;
    const GroupSortItem *gb = (const GroupSortItem *) b;

    if (ga->group_oid != gb->group_oid)
        return ga->group_oid < gb->group_oid ? -1 : 1;
    if (ga->is_index != gb->is_index)
        return ga->is_index ? 1 : -1;
    if (ga->item.reloid != gb->item.reloid)
        return ga->item.reloid < gb->item.reloid ? -1 : 1;
    return 0;
}

/*
 * group_database_items - order items so tables are followed by their indexes
 *
 * Sets group_size: the number of indexes plus one for a table, 0 for an
 * index that follows its table, and 1 for an index whose table is not part
 * of the scan.  The order of the items does not change the database
 * checksum, which aggregates per-relation results order-independently.
 */
void
group_database_items(ChecksumRelationItem *items, uint32 nitems)
{
    GroupSortItem *sorted = palloc(sizeof(GroupSortItem) * Max(nitems, 1));
    uint32      i;

    for (i = 0; i < nitems; i++)
    {
        sorted[i].item = items[i];
        sorted[i].is_index = (items[i].relkind == RELKIND_INDEX);
        sorted[i].group_oid = sorted[i].is_index ?
            IndexGetRelation(items[i].reloid, true) : items[i].reloid;

        /* A concurrently dropped index: leave it to the per-relation path. */
        if (!OidIsValid(sorted[i].group_oid))
            sorted[i].group_oid = items[i].reloid;
    }

    qsort(sorted, nitems, sizeof(GroupSortItem), group_sort_cmp);

    i = 0;
    while (i < nitems)
    {
        uint32      j = i + 1;

        if (!sorted[i].is_index)
        {
            while (j < nitems && sorted[j].is_index &&
                   sorted[j].group_oid == sorted[i].item.reloid)
                j++;
        }

        items[i] = sorted[i].item;
        items[i].group_size = j - i;
        for (uint32 k = i + 1; k < j; k++)
        {
            items[k] = sorted[k].item;
            items[k].group_size = 0;
        }
        i = j;
    }

    pfree(sorted);
}
