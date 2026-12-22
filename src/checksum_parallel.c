/*-------------------------------------------------------------------------
 *
 * checksum_parallel.c
 *    Dynamic shared-memory parallel checksum execution
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"
#include "fmgr.h"
#include "access/heapam.h"
#include "access/brin.h"
#include "access/nbtree.h"
#include "access/parallel.h"
#include "catalog/index.h"
#include "catalog/pg_am.h"
#include "miscadmin.h"
#include "storage/dsm.h"
#include "storage/sharedfileset.h"
#include "storage/shm_toc.h"
#include "utils/lsyscache.h"
#include "utils/rel.h"
#include "utils/sharedtuplestore.h"
#include "utils/snapmgr.h"

#include "checksum_internal.h"
#include "checksum_hash.h"
#include "checksum_progress.h"
#include "checksum_parallel.h"
#include "checksum_scan.h"
#include "checksum_relation.h"
#include "checksum_throttle.h"

/*-------------------------------------------------------------------------
 * Parallel scan implementation
 *-------------------------------------------------------------------------
 *
 * The serial block-range helpers live in checksum_scan.c.  This module
 * splits a scan into block or relation ranges and gives each range to the
 * leader or a worker through an atomic work counter.  Because the
 * aggregation is order- and partition-independent, both paths produce
 * identical results.
 */

/*
 * pg_integrity_checksums_block_chunk - blocks per claim of a parallel scan
 *
 * Small claims balance the work; large ones let each participant read long
 * runs of consecutive blocks, which the read stream and the kernel can read
 * ahead.  Like a parallel sequential scan, aim for about
 * PG_INTEGRITY_CHECKSUMS_NCHUNKS claims, rounded up to a power of two and
 * kept between PG_INTEGRITY_CHECKSUMS_BLOCK_CHUNK and
 * PG_INTEGRITY_CHECKSUMS_MAX_BLOCK_CHUNK blocks.
 *
 * "toast_blocks" are the TOAST blocks that a logical scan reads along with the
 * nblocks heap blocks.  A claim is made smaller by their share, down to one
 * heap block: a few heap blocks can point to gigabytes of TOAST values, and
 * one participant would get them all.
 */
uint32
pg_integrity_checksums_block_chunk(BlockNumber nblocks,
                                   BlockNumber toast_blocks)
{
    uint32      chunk = PG_INTEGRITY_CHECKSUMS_BLOCK_CHUNK;

    while (chunk < PG_INTEGRITY_CHECKSUMS_MAX_BLOCK_CHUNK &&
           nblocks / chunk > PG_INTEGRITY_CHECKSUMS_NCHUNKS)
        chunk *= 2;

    if (nblocks > 0)
        chunk = Max(chunk / (1 + toast_blocks / nblocks), 1);

    return chunk;
}

/*
 * pg_integrity_checksums_cap_workers - no more workers than there are claims
 *
 * This avoids paying worker startup cost for small relations.
 */
static int
pg_integrity_checksums_cap_workers(int workers, BlockNumber nblocks,
                                   BlockNumber toast_blocks)
{
    uint32      chunk = Min(pg_integrity_checksums_block_chunk(nblocks,
                                                               toast_blocks),
                            PG_INTEGRITY_CHECKSUMS_BLOCK_CHUNK);
    uint32      claims = nblocks / chunk + (nblocks % chunk != 0);

    return Min(workers, (int) claims);
}

/*
 * pg_integrity_checksums_parallel_consume - claim the next range of items
 *
 * Atomically advances the shared counter and returns the resulting range
 * [start, end). Returns false when all items have been claimed. This
 * self-balancing scheme keeps all participants busy regardless of how many
 * workers actually started.
 */
bool
pg_integrity_checksums_parallel_consume(ChecksumParallelState *state,
                                        uint32 chunk, uint32 *start,
                                        uint32 *end)
{
    uint32      first = pg_atomic_fetch_add_u32(&state->next_item, chunk);

    if (first >= state->nitems)
        return false;

    *start = first;

    /*
     * Compute the end without first + chunk, which could wrap around for a
     * relation with close to 2^32 blocks.
     */
    if (chunk >= state->nitems - first)
        *end = state->nitems;
    else
        *end = first + chunk;

    return true;
}

/*
 * run_block_task - claim block chunks and scan them
 *
 * Shared by the leader and the workers of a table or index scan.  Claims
 * chunks of blocks from the shared counter until none remain and
 * accumulates them into agg, which has the kind state->agg_kind.
 */
static void
run_block_task(ChecksumParallelState *state, Snapshot snapshot,
               ChecksumAggregate *agg)
{
    ChecksumAlgo algo = state->algo;
    ChecksumBlockSource src;

    /* Every participant reads the chunks it claims as one stream. */
    checksum_block_source_shared(&src, state);

    switch (state->task_type)
    {
        case CHECKSUM_TASK_TABLE_PHYSICAL:
        case CHECKSUM_TASK_TABLE_LOGICAL:
            {
                Relation    rel = relation_open(state->reloid, AccessShareLock);
                BufferAccessStrategy bstrategy = GetAccessStrategy(BAS_BULKREAD);

                if (state->task_type == CHECKSUM_TASK_TABLE_PHYSICAL)
                    scan_table_blocks_physical(rel, &src,
                                               state->include_header,
                                               snapshot, algo, agg,
                                               bstrategy);
                else
                    scan_table_blocks_logical(rel, &src, snapshot,
                                              algo, agg, bstrategy, NULL);

                relation_close(rel, AccessShareLock);
                FreeAccessStrategy(bstrategy);
                break;
            }
        case CHECKSUM_TASK_INDEX_PHYSICAL:
            {
                Relation    idxRel = index_open(state->reloid, AccessShareLock);
                bool        is_brin = (idxRel->rd_rel->relam == BRIN_AM_OID);
                BufferAccessStrategy bstrategy = GetAccessStrategy(BAS_BULKREAD);

                scan_index_blocks_physical(idxRel, &src, is_brin,
                                           algo, agg, bstrategy);

                index_close(idxRel, AccessShareLock);
                FreeAccessStrategy(bstrategy);
                break;
            }
        case CHECKSUM_TASK_INDEX_LOGICAL:
            {
                IndexLogicalScanState scanstate;

                /* scanstate owns its buffer strategy. */
                if (!pg_index_logical_scan_init(state->reloid, snapshot,
                                                &scanstate))
                    elog(ERROR, "could not initialize logical index scan for index %u",
                         state->reloid);

                pg_index_logical_scan_blocks(&scanstate, &src, algo, agg);

                pg_index_logical_scan_end(&scanstate);
                break;
            }
        default:
            elog(ERROR, "unexpected checksum block task type %d",
                 (int) state->task_type);
    }
}

/*
 * unpack_names - split the NUL-separated column names of a bucket scan into
 * an array
 */
static char **
unpack_names(char *buf, int n)
{
    char      **names = palloc(sizeof(char *) * Max(n, 1));
    int         k;

    for (k = 0; k < n; k++)
    {
        names[k] = buf;
        buf += strlen(buf) + 1;
    }

    return names;
}

/*
 * pg_integrity_checksums_parallel_worker_main - entry point for parallel workers
 *
 * Restores the shared scan state and snapshot, then consumes items from the
 * shared atomic counter until none remain, writing a fixed-size result back
 * to shared memory before exiting.
 */
PGDLLEXPORT void
pg_integrity_checksums_parallel_worker_main(dsm_segment *seg, shm_toc *toc)
{
    ChecksumParallelState *state = shm_toc_lookup(toc, CHECKSUM_KEY_STATE, false);
    ChecksumWorkerResult *results = shm_toc_lookup(toc, CHECKSUM_KEY_RESULTS, false);
    int         worker_number = ParallelWorkerNumber;
    ChecksumWorkerResult *myresult = &results[worker_number];
    Snapshot    snapshot = NULL;
    uint32      start;
    uint32      end;

    myresult->state = 0;
    myresult->count = 0;
    myresult->skipped = 0;

    checksum_throttle_share(&state->nparticipants);

    if (state->snapshot_size > 0)
    {
        char       *snap = shm_toc_lookup(toc, CHECKSUM_KEY_SNAPSHOT, false);

        snapshot = RestoreSnapshot(snap);
    }

    switch (state->task_type)
    {
        case CHECKSUM_TASK_TABLE_PHYSICAL:
        case CHECKSUM_TASK_TABLE_LOGICAL:
        case CHECKSUM_TASK_INDEX_PHYSICAL:
        case CHECKSUM_TASK_INDEX_LOGICAL:
            {
                ChecksumAggregate agg;

                checksum_agg_init(&agg, state->agg_kind);

                /*
                 * The restored snapshot must be registered or active before
                 * heap visibility checks use it (PostgreSQL asserts this).
                 * Make it the active snapshot, as the database task does.
                 */
                if (snapshot != NULL)
                    PushActiveSnapshot(snapshot);

                run_block_task(state, snapshot, &agg);

                if (snapshot != NULL)
                    PopActiveSnapshot();

                myresult->state = agg.state;
                myresult->count = agg.count;
                break;
            }
        case CHECKSUM_TASK_TABLE_BUCKETS:
            {
                char      **keynames;
                pg_atomic_uint64 *shared = NULL;
                const bool *wanted = NULL;
                SharedTuplestoreAccessor *rows = NULL;

                keynames = unpack_names(shm_toc_lookup(toc, CHECKSUM_KEY_KEYNAMES,
                                                       false),
                                        state->nkeys + state->ncolumns);
                if (state->rows)
                {
                    SharedFileSet *fileset = shm_toc_lookup(toc, CHECKSUM_KEY_FILESET,
                                                            false);

                    SharedFileSetAttach(fileset, seg);
                    rows = sts_attach(shm_toc_lookup(toc, CHECKSUM_KEY_STS, false),
                                      ParallelWorkerNumber + 1, fileset);
                    if (state->has_wanted)
                        wanted = shm_toc_lookup(toc, CHECKSUM_KEY_WANTED, false);
                }
                else
                    shared = shm_toc_lookup(toc, CHECKSUM_KEY_BUCKETS, false);

                if (snapshot != NULL)
                    PushActiveSnapshot(snapshot);

                pg_table_bucket_parallel_task(state, keynames,
                                              keynames + state->nkeys,
                                              shared, wanted, rows, snapshot);

                if (snapshot != NULL)
                    PopActiveSnapshot();
                break;
            }
        case CHECKSUM_TASK_DATABASE_PHYSICAL:
        case CHECKSUM_TASK_DATABASE_LOGICAL:
            {
                ChecksumRelationItem *items = shm_toc_lookup(toc, CHECKSUM_KEY_ITEMS, false);
                bool        physical = (state->task_type == CHECKSUM_TASK_DATABASE_PHYSICAL);
                ChecksumAggregate agg;
                bool        pushed = false;

                checksum_agg_init(&agg, state->agg_kind);

                /*
                 * The relation checksum functions rely on GetActiveSnapshot(),
                 * so push the leader's snapshot to keep the whole database
                 * consistent.
                 */
                if (snapshot != NULL)
                {
                    PushActiveSnapshot(snapshot);
                    pushed = true;
                }

                while (pg_integrity_checksums_parallel_consume(state, 1, &start, &end))
                {
                    compute_database_items(items, start, end, physical,
                                           state->algo, &agg,
                                           &myresult->skipped);
                }

                if (pushed)
                    PopActiveSnapshot();

                myresult->state = agg.state;
                myresult->count = agg.count;
                break;
            }
        default:
            elog(ERROR, "unknown checksum parallel task type %d",
                 (int) state->task_type);
    }

    checksum_throttle_leave();
}

/*
 * pg_integrity_checksums_parallel_scan_blocks - run a block-based scan in parallel
 *
 * Sets up the shared memory segment, launches the requested workers, lets the
 * leader participate in the scan, and merges every participant's result
 * into "agg"; the participants aggregate with the same kind.
 */
void
pg_integrity_checksums_parallel_scan_blocks(ChecksumTaskType task_type, Oid reloid,
                                            bool include_header, uint32 nblocks,
                                            int workers, ChecksumAlgo algo,
                                            ChecksumAggregate *agg)
{
    ParallelContext *pcxt;
    ParallelContext *volatile pcxt_cleanup = NULL;
    shm_toc_estimator e;
    ChecksumParallelState *state;
    ChecksumWorkerResult *results;
    Snapshot    snapshot = NULL;
    uint32      snapshot_size = 0;
    bool        needs_snapshot = (task_type == CHECKSUM_TASK_TABLE_PHYSICAL ||
                                  task_type == CHECKSUM_TASK_TABLE_LOGICAL ||
                                  task_type == CHECKSUM_TASK_INDEX_LOGICAL);
    BlockNumber toast_blocks = 0;
    int         i;

    /* Only a logical table checksum reads the TOAST values. */
    if (task_type == CHECKSUM_TASK_TABLE_LOGICAL)
    {
        /* The caller holds the lock. */
        Relation    rel = relation_open(reloid, NoLock);

        toast_blocks = pg_integrity_checksums_toast_blocks(rel);
        relation_close(rel, NoLock);
    }

    workers = pg_integrity_checksums_cap_workers(workers, nblocks,
                                                 toast_blocks);
    if (workers <= 0)
        return;

    if (needs_snapshot)
    {
        snapshot = pg_integrity_checksums_get_snapshot();
        snapshot_size = (uint32) EstimateSnapshotSpace(snapshot);
    }

    /*
     * CreateParallelContext() requires parallel mode to be active.  It also
     * makes IsInParallelMode() true in the leader, which prevents the leader
     * from starting a nested parallel scan when it processes its own share
     * of a database scan.
     */
    EnterParallelMode();

    PG_TRY();
    {
        pcxt = CreateParallelContext("pg_integrity_checksums",
                                     "pg_integrity_checksums_parallel_worker_main",
                                     workers);
        pcxt_cleanup = pcxt;

        shm_toc_initialize_estimator(&e);
        shm_toc_estimate_chunk(&e, sizeof(ChecksumParallelState));
        shm_toc_estimate_chunk(&e, sizeof(ChecksumWorkerResult) * workers);
        if (snapshot_size > 0)
            shm_toc_estimate_chunk(&e, snapshot_size);
        shm_toc_estimate_keys(&e, 3);
        pcxt->estimator = e;

        InitializeParallelDSM(pcxt);

        state = shm_toc_allocate(pcxt->toc, sizeof(ChecksumParallelState));
        shm_toc_insert(pcxt->toc, CHECKSUM_KEY_STATE, state);
        state->task_type = task_type;
        state->reloid = reloid;
        state->include_header = include_header;
        state->algo = algo;
        state->agg_kind = agg->kind;
        state->nitems = nblocks;
        state->block_chunk = pg_integrity_checksums_block_chunk(nblocks,
                                                                toast_blocks);
        state->snapshot_size = snapshot_size;
        pg_atomic_init_u32(&state->next_item, 0);
        pg_atomic_init_u32(&state->nparticipants, pcxt->nworkers + 1);

        results = shm_toc_allocate(pcxt->toc, sizeof(ChecksumWorkerResult) * workers);
        shm_toc_insert(pcxt->toc, CHECKSUM_KEY_RESULTS, results);
        memset(results, 0, sizeof(ChecksumWorkerResult) * workers);

        if (snapshot_size > 0)
        {
            char       *snap = shm_toc_allocate(pcxt->toc, snapshot_size);

            SerializeSnapshot(snapshot, snap);
            shm_toc_insert(pcxt->toc, CHECKSUM_KEY_SNAPSHOT, snap);
        }

        checksum_throttle_share(&state->nparticipants);
        LaunchParallelWorkers(pcxt);
        /* Subtract, as a worker may have finished and left already. */
        pg_atomic_fetch_sub_u32(&state->nparticipants,
                                pcxt->nworkers - pcxt->nworkers_launched);

        if (pcxt->nworkers_launched > 0)
            WaitForParallelWorkersToAttach(pcxt);

        /*
         * The leader processes its own share of the work, then folds its
         * result in exactly like a worker's.
         */
        {
            ChecksumAggregate leader;

            checksum_agg_init(&leader, agg->kind);
            run_block_task(state, snapshot, &leader);
            checksum_agg_merge(agg, leader.state, leader.count);
        }

        checksum_throttle_leave();
        if (pcxt->nworkers_launched > 0)
            WaitForParallelWorkersToFinish(pcxt);

        /* Fold in the workers' results. */
        for (i = 0; i < workers; i++)
        {
            if (pcxt->worker[i].bgwhandle != NULL)
                checksum_agg_merge(agg, results[i].state, results[i].count);
        }
    }
    PG_CATCH();
    {
        checksum_throttle_share(NULL);
        if (pcxt_cleanup != NULL)
            DestroyParallelContext(pcxt_cleanup);
        ExitParallelMode();
        PG_RE_THROW();
    }
    PG_END_TRY();

    checksum_throttle_share(NULL);
    DestroyParallelContext(pcxt);
    ExitParallelMode();
}

/*
 * pg_integrity_checksums_parallel_scan_database - run a database scan in parallel
 */
void
pg_integrity_checksums_parallel_scan_database(bool physical,
                                              ChecksumRelationItem *items,
                                              uint32 nitems,
                                              int workers, ChecksumAlgo algo,
                                              ChecksumAggregate *agg,
                                              uint32 *skipped)
{
    ParallelContext *pcxt;
    ParallelContext *volatile pcxt_cleanup = NULL;
    shm_toc_estimator e;
    ChecksumParallelState *state;
    ChecksumWorkerResult *results;
    ChecksumRelationItem *ditems;
    Snapshot    snapshot;
    uint32      snapshot_size;
    uint32      start;
    uint32      end;
    uint32      local_skipped = 0;
    int         i;

    /*
     * Propagate a consistent snapshot to the workers so that every relation
     * is checksummed as of the same point in time, exactly like the serial
     * path.
     */
    snapshot = pg_integrity_checksums_get_snapshot();
    snapshot_size = (uint32) EstimateSnapshotSpace(snapshot);

    /*
     * On PostgreSQL 17+ the leader checksums its share of the relations in
     * internal subtransactions while in parallel mode, and committing one
     * runs CommandCounterIncrement(), which fails in parallel mode once the
     * current command ID has been used: "cannot start commands during a
     * parallel operation".  The calling statement uses it when it writes
     * (CREATE TABLE AS, INSERT ... SELECT), so every relation of the
     * leader's share failed there (skipped with a warning when not strict).
     * Advance the command counter before entering parallel mode, as SPI does
     * between the statements of a volatile function; the scan snapshot is a
     * copy with its own command ID and does not change.
     */
    CommandCounterIncrement();

    EnterParallelMode();

    PG_TRY();
    {
        pcxt = CreateParallelContext("pg_integrity_checksums",
                                     "pg_integrity_checksums_parallel_worker_main",
                                     workers);
        pcxt_cleanup = pcxt;

        shm_toc_initialize_estimator(&e);
        shm_toc_estimate_chunk(&e, sizeof(ChecksumParallelState));
        shm_toc_estimate_chunk(&e, sizeof(ChecksumWorkerResult) * workers);
        shm_toc_estimate_chunk(&e, sizeof(ChecksumRelationItem) * nitems);
        shm_toc_estimate_chunk(&e, snapshot_size);
        shm_toc_estimate_keys(&e, 4);
        pcxt->estimator = e;

        InitializeParallelDSM(pcxt);

        state = shm_toc_allocate(pcxt->toc, sizeof(ChecksumParallelState));
        shm_toc_insert(pcxt->toc, CHECKSUM_KEY_STATE, state);
        state->task_type = physical ? CHECKSUM_TASK_DATABASE_PHYSICAL
                                    : CHECKSUM_TASK_DATABASE_LOGICAL;
        state->reloid = InvalidOid;
        state->include_header = false;
        state->algo = algo;
        state->agg_kind = agg->kind;
        state->nitems = nitems;
        state->block_chunk = 0;     /* claims whole relations */
        state->snapshot_size = snapshot_size;
        pg_atomic_init_u32(&state->next_item, 0);
        pg_atomic_init_u32(&state->nparticipants, pcxt->nworkers + 1);

        results = shm_toc_allocate(pcxt->toc, sizeof(ChecksumWorkerResult) * workers);
        shm_toc_insert(pcxt->toc, CHECKSUM_KEY_RESULTS, results);
        memset(results, 0, sizeof(ChecksumWorkerResult) * workers);

        {
            char       *snap = shm_toc_allocate(pcxt->toc, snapshot_size);

            SerializeSnapshot(snapshot, snap);
            shm_toc_insert(pcxt->toc, CHECKSUM_KEY_SNAPSHOT, snap);
        }

        ditems = shm_toc_allocate(pcxt->toc,
                                  sizeof(ChecksumRelationItem) * nitems);
        memcpy(ditems, items, sizeof(ChecksumRelationItem) * nitems);
        shm_toc_insert(pcxt->toc, CHECKSUM_KEY_ITEMS, ditems);

        checksum_throttle_share(&state->nparticipants);
        LaunchParallelWorkers(pcxt);
        /* Subtract, as a worker may have finished and left already. */
        pg_atomic_fetch_sub_u32(&state->nparticipants,
                                pcxt->nworkers - pcxt->nworkers_launched);

        if (pcxt->nworkers_launched > 0)
            WaitForParallelWorkersToAttach(pcxt);

        /*
         * The leader processes its own share of the relations.  Like the
         * workers, it records the per-relation outcome in the shared copy of
         * the items, which is copied back once everybody has finished.
         */
        while (pg_integrity_checksums_parallel_consume(state, 1, &start, &end))
        {
            checksum_progress_relations_claimed(start, pcxt->nworkers_launched);
            compute_database_items(ditems, start, end, physical, algo, agg,
                                   &local_skipped);
        }
        checksum_progress_relations_claimed(nitems, pcxt->nworkers_launched);

        checksum_throttle_leave();
        if (pcxt->nworkers_launched > 0)
            WaitForParallelWorkersToFinish(pcxt);

        memcpy(items, ditems, sizeof(ChecksumRelationItem) * nitems);

        for (i = 0; i < workers; i++)
        {
            if (pcxt->worker[i].bgwhandle != NULL)
            {
                checksum_agg_merge(agg, results[i].state, results[i].count);
                local_skipped += results[i].skipped;
            }
        }

    }
    PG_CATCH();
    {
        checksum_throttle_share(NULL);
        if (pcxt_cleanup != NULL)
            DestroyParallelContext(pcxt_cleanup);
        ExitParallelMode();
        PG_RE_THROW();
    }
    PG_END_TRY();

    checksum_throttle_share(NULL);
    DestroyParallelContext(pcxt);
    ExitParallelMode();

    if (skipped != NULL)
        *skipped = local_skipped;
}


/*
 * diff_scan_toast_blocks - TOAST blocks that a diff scan reads
 *
 * 0 when none of the chosen columns and keys can have TOAST values: small
 * claims would then only slow down the scan of the heap.
 */
static BlockNumber
diff_scan_toast_blocks(const ChecksumDiffParallelScan *scan)
{
    /* The caller holds the lock. */
    Relation    rel = relation_open(scan->reloid, NoLock);
    TupleDesc   tupdesc = RelationGetDescr(rel);
    bool        toasted = (scan->ncolumns == 0);    /* all columns are read */
    BlockNumber toast_blocks;
    int         k;

    for (k = 0; k < scan->nkeys + scan->ncolumns && !toasted; k++)
    {
        const char *name = k < scan->nkeys ?
            scan->keynames[k] : scan->columns[k - scan->nkeys];
        AttrNumber  attnum = get_attnum(scan->reloid, name);

        /* A missing column is reported by the scan. */
        toasted = attnum > 0 &&
            TupleDescAttr(tupdesc, attnum - 1)->attlen == -1;
    }

    toast_blocks = toasted ? pg_integrity_checksums_toast_blocks(rel) : 0;
    relation_close(rel, NoLock);

    return toast_blocks;
}

/*
 * pg_integrity_checksums_parallel_scan_diff - a diff scan of one heap
 * relation in parallel
 *
 * The leader and the workers claim chunks of blocks like a table scan.  For
 * key buckets and block ranges each participant accumulates its rows into
 * private per-bucket accumulators and adds them, once, into a shared array
 * of (sum, count) pairs with atomic additions; the logical accumulator is a
 * plain sum, so the order does not matter.  The result is merged into the
 * caller's aggs array (nbuckets entries), which may already hold the rows
 * of other partitions.
 *
 * For rows, each participant writes the rows of the wanted buckets to its
 * own file of a shared tuplestore; the leader reads them all once the
 * workers are done and hands each to row_cb.
 *
 * The caller must have checked that workers > 0, that the relation can use
 * parallel workers and that its rows are hashed in their own column order.
 */
void
pg_integrity_checksums_parallel_scan_diff(const ChecksumDiffParallelScan *scan,
                                          Snapshot snapshot)
{
    ParallelContext *pcxt;
    ParallelContext *volatile pcxt_cleanup = NULL;
    shm_toc_estimator e;
    ChecksumParallelState *state;
    ChecksumWorkerResult *results;
    pg_atomic_uint64 *shared = NULL;
    bool       *wanted = NULL;
    SharedTuplestoreAccessor *rows = NULL;
    Size        names_size = 1;
    Size        shared_size = sizeof(pg_atomic_uint64) * 2 * (Size) scan->nbuckets;
    Size        wanted_size = sizeof(bool) * (Size) scan->nbuckets;
    BlockNumber toast_blocks = diff_scan_toast_blocks(scan);
    int         workers = pg_integrity_checksums_cap_workers(scan->workers,
                                                             scan->nblocks,
                                                             toast_blocks);
    Size        sts_size = sts_estimate(workers + 1);
    uint32      snapshot_size = (uint32) EstimateSnapshotSpace(snapshot);
    int         nkeys_toc = 5;
    int         k;
    uint32      b;

    for (k = 0; k < scan->nkeys; k++)
        names_size += strlen(scan->keynames[k]) + 1;
    for (k = 0; k < scan->ncolumns; k++)
        names_size += strlen(scan->columns[k]) + 1;

    EnterParallelMode();

    PG_TRY();
    {
        char       *names;
        char       *p;

        pcxt = CreateParallelContext("pg_integrity_checksums",
                                     "pg_integrity_checksums_parallel_worker_main",
                                     workers);
        pcxt_cleanup = pcxt;

        shm_toc_initialize_estimator(&e);
        shm_toc_estimate_chunk(&e, sizeof(ChecksumParallelState));
        shm_toc_estimate_chunk(&e, sizeof(ChecksumWorkerResult) * workers);
        shm_toc_estimate_chunk(&e, snapshot_size);
        shm_toc_estimate_chunk(&e, names_size);
        if (scan->rows)
        {
            shm_toc_estimate_chunk(&e, sts_size);
            shm_toc_estimate_chunk(&e, sizeof(SharedFileSet));
            nkeys_toc += 2;
            if (scan->wanted != NULL)
            {
                shm_toc_estimate_chunk(&e, wanted_size);
                nkeys_toc++;
            }
        }
        else
            shm_toc_estimate_chunk(&e, shared_size);
        shm_toc_estimate_keys(&e, nkeys_toc);
        pcxt->estimator = e;

        InitializeParallelDSM(pcxt);

        state = shm_toc_allocate(pcxt->toc, sizeof(ChecksumParallelState));
        shm_toc_insert(pcxt->toc, CHECKSUM_KEY_STATE, state);
        memset(state, 0, sizeof(ChecksumParallelState));
        state->task_type = CHECKSUM_TASK_TABLE_BUCKETS;
        state->reloid = scan->reloid;
        state->include_header = false;
        state->algo = scan->algo;
        state->nitems = scan->nblocks;
        state->block_chunk = pg_integrity_checksums_block_chunk(scan->nblocks,
                                                                toast_blocks);
        state->snapshot_size = snapshot_size;
        state->nbuckets = scan->nbuckets;
        state->nkeys = scan->nkeys;
        state->ncolumns = scan->ncolumns;
        state->blocks_per_range = scan->blocks_per_range;
        state->rows = scan->rows;
        state->has_wanted = scan->rows && scan->wanted != NULL;
        pg_atomic_init_u32(&state->next_item, 0);
        pg_atomic_init_u32(&state->nparticipants, pcxt->nworkers + 1);

        /* Not used by diff scans, but every worker looks it up. */
        results = shm_toc_allocate(pcxt->toc, sizeof(ChecksumWorkerResult) * workers);
        shm_toc_insert(pcxt->toc, CHECKSUM_KEY_RESULTS, results);
        memset(results, 0, sizeof(ChecksumWorkerResult) * workers);

        {
            char       *snap = shm_toc_allocate(pcxt->toc, snapshot_size);

            SerializeSnapshot(snapshot, snap);
            shm_toc_insert(pcxt->toc, CHECKSUM_KEY_SNAPSHOT, snap);
        }

        names = shm_toc_allocate(pcxt->toc, names_size);
        p = names;
        for (k = 0; k < scan->nkeys + scan->ncolumns; k++)
        {
            const char *name = k < scan->nkeys ?
                scan->keynames[k] : scan->columns[k - scan->nkeys];
            Size        len = strlen(name) + 1;

            memcpy(p, name, len);
            p += len;
        }
        *p = '\0';
        shm_toc_insert(pcxt->toc, CHECKSUM_KEY_KEYNAMES, names);

        if (scan->rows)
        {
            SharedFileSet *fileset = shm_toc_allocate(pcxt->toc, sizeof(SharedFileSet));
            SharedTuplestore *sts = shm_toc_allocate(pcxt->toc, sts_size);

            SharedFileSetInit(fileset, pcxt->seg);
            shm_toc_insert(pcxt->toc, CHECKSUM_KEY_FILESET, fileset);
            rows = sts_initialize(sts, workers + 1, 0, 0,
                                  SHARED_TUPLESTORE_SINGLE_PASS, fileset,
                                  "pg_integrity_checksums_rows");
            shm_toc_insert(pcxt->toc, CHECKSUM_KEY_STS, sts);

            if (scan->wanted != NULL)
            {
                wanted = shm_toc_allocate(pcxt->toc, wanted_size);
                memcpy(wanted, scan->wanted, wanted_size);
                shm_toc_insert(pcxt->toc, CHECKSUM_KEY_WANTED, wanted);
            }
        }
        else
        {
            shared = shm_toc_allocate(pcxt->toc, shared_size);
            for (b = 0; b < 2 * scan->nbuckets; b++)
                pg_atomic_init_u64(&shared[b], 0);
            shm_toc_insert(pcxt->toc, CHECKSUM_KEY_BUCKETS, shared);
        }

        checksum_throttle_share(&state->nparticipants);
        LaunchParallelWorkers(pcxt);
        /* Subtract, as a worker may have finished and left already. */
        pg_atomic_fetch_sub_u32(&state->nparticipants,
                                pcxt->nworkers - pcxt->nworkers_launched);

        if (pcxt->nworkers_launched > 0)
            WaitForParallelWorkersToAttach(pcxt);

        /* The leader scans its own share like a worker. */
        pg_table_bucket_parallel_task(state, scan->keynames, scan->columns,
                                      shared, wanted, rows, snapshot);

        checksum_throttle_leave();
        if (pcxt->nworkers_launched > 0)
            WaitForParallelWorkersToFinish(pcxt);

        if (scan->rows)
        {
            MinimalTuple record;

            sts_begin_parallel_scan(rows);
            while ((record = sts_parallel_scan_next(rows, NULL)) != NULL)
            {
                scan->row_cb(record, scan->row_arg);
                CHECK_FOR_INTERRUPTS();
            }
            sts_end_parallel_scan(rows);
        }
        else
        {
            for (b = 0; b < scan->nbuckets; b++)
            {
                uint64      sum = pg_atomic_read_u64(&shared[2 * b]);
                uint64      count = pg_atomic_read_u64(&shared[2 * b + 1]);

                checksum_agg_merge(&scan->aggs[b], sum, count);
            }
        }
    }
    PG_CATCH();
    {
        checksum_throttle_share(NULL);
        if (pcxt_cleanup != NULL)
            DestroyParallelContext(pcxt_cleanup);
        ExitParallelMode();
        PG_RE_THROW();
    }
    PG_END_TRY();

    checksum_throttle_share(NULL);
    DestroyParallelContext(pcxt);
    ExitParallelMode();
}
