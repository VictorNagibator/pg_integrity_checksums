/*-------------------------------------------------------------------------
 *
 * pg_integrity_checksums.c
 *    Extension entry point and shared configuration helpers
 *
 * The checksum implementation is split across the checksum_*.c modules;
 * checksum_internal.h holds the core definitions they all share, and each
 * module's interface is in its own checksum_<module>.h.  This file owns
 * module loading, the extension GUCs and the common snapshot/worker helpers.
 *
 * Portions Copyright (c) 1996-2026, PostgreSQL Global Development Group
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"
#include "fmgr.h"
#include "funcapi.h"
#include "access/htup_details.h"
#include "access/xact.h"
#include "catalog/pg_class.h"
#include "miscadmin.h"
#include "utils/guc.h"
#include "utils/inval.h"
#include "utils/snapmgr.h"
#include "utils/syscache.h"
#include "utils/tuplestore.h"

#include "pg_integrity_checksums.h"
#include "checksum_internal.h"
#include "checksum_hash.h"
#include "checksum_types.h"
#include "checksum_throttle.h"

PG_MODULE_MAGIC;

/*-------------------------------------------------------------------------
 * Configuration and shared helpers
 *-------------------------------------------------------------------------
 */

/*
 * pg_integrity_checksums_workers - GUC controlling the number of parallel workers
 *
 * A value of 0 (the default) disables parallelism, preserving the original
 * single-backend behavior. A positive value requests a specific number of
 * workers, clamped by max_parallel_workers and by the number of blocks (or
 * relations) being scanned. Parallelism is also skipped when we are already
 * running inside a parallel worker, since workers cannot be nested.
 */
static int pg_integrity_checksums_workers = 0;

/*
 * pg_integrity_checksums_strict - GUC controlling database-scan skip behavior
 *
 * When true (the default), a relation that cannot be checksummed (invalid
 * index, unsupported relation kind, or a scan error) aborts the database
 * checksum.  When false, such a relation is skipped with a warning and the
 * result silently excludes it, so a corrupt table no longer shows up as a
 * changed checksum; that is only appropriate for ad-hoc use.
 */
bool pg_integrity_checksums_strict = true;

/* Upper bound for the GUC; mirrors the sanity limit of parallel workers. */
#define PG_INTEGRITY_CHECKSUMS_MAX_WORKERS 1024

/*
 * _PG_init - extension load-time initialization
 *
 * Registers the extension GUCs and the syscache invalidation callbacks used
 * by the canonical logical type cache.
 */
void
_PG_init(void)
{
    DefineCustomIntVariable("pg_integrity_checksums.workers",
                            "Number of parallel workers for checksum computation.",
                            "Zero disables parallelism, a positive value "
                            "requests a specific number of workers.",
                            &pg_integrity_checksums_workers,
                            0, 0, PG_INTEGRITY_CHECKSUMS_MAX_WORKERS,
                            PGC_USERSET, 0,
                            NULL, NULL, NULL);

    DefineCustomBoolVariable("pg_integrity_checksums.strict",
                             "Fail instead of skipping relations.",
                             "When enabled (the default), database checksum "
                             "functions abort if a relation cannot be "
                             "checksummed (invalid index, unsupported "
                             "relation kind, or error).  When disabled, such "
                             "relations are skipped with a warning.",
                             &pg_integrity_checksums_strict,
                             true,
                             PGC_USERSET, 0,
                             NULL, NULL, NULL);

    DefineCustomIntVariable("pg_integrity_checksums.max_read_rate",
                            "Limits how fast checksum scans read from storage.",
                            "The limit is per second and for all processes "
                            "of a parallel scan together.  Blocks found in "
                            "shared buffers do not count.  Zero means no "
                            "limit.",
                            &pg_integrity_checksums_max_read_rate,
                            0, 0, INT_MAX,
                            PGC_USERSET, GUC_UNIT_KB,
                            NULL, NULL, NULL);

    CacheRegisterSyscacheCallback(TYPEOID, logical_type_cache_invalidate, 0);

    /* The type cache also holds FmgrInfo for type send/output functions. */
    CacheRegisterSyscacheCallback(PROCOID, logical_type_cache_invalidate, 0);
}

/*
 * pg_integrity_checksums_worker_count_for - worker count for scanning rel
 *
 * Temporary relations live in the buffers of the owning backend, which a
 * parallel worker must not access ("cannot access temporary tables during a
 * parallel operation"), so they are always scanned serially.
 */
int
pg_integrity_checksums_worker_count_for(Relation rel)
{
    if (RelationUsesLocalBuffers(rel))
        return 0;

    return pg_integrity_checksums_worker_count();
}

/*
 * pg_integrity_checksums_worker_count - determine how many parallel workers to use
 *
 * Returns 0 when the scan should run in a single backend.  This happens
 * when the GUC is zero (the default), when max_parallel_workers or
 * max_worker_processes is zero, or when parallel mode is already active
 * (a parallel context cannot be nested).  Otherwise the GUC value is
 * clamped to max_parallel_workers and max_worker_processes.  Callers further
 * clamp the result to the amount of work available.
 */
int
pg_integrity_checksums_worker_count(void)
{
    int         workers = pg_integrity_checksums_workers;

    if (workers <= 0)
        return 0;

    if (workers > max_parallel_workers)
        workers = max_parallel_workers;

    /*
     * Custom parallel contexts consume slots from max_worker_processes, not
     * from the per-query max_parallel_workers allowance; clamp to both.
     */
    if (workers > max_worker_processes)
        workers = max_worker_processes;

    /* Parallel workers cannot launch nested parallel workers. */
    if (IsInParallelMode())
        return 0;

    return workers;
}

/*
 * pg_integrity_checksums_get_snapshot - return the snapshot used for heap scans
 *
 * Uses the active snapshot when one is available and falls back to the
 * transaction snapshot otherwise. Both the serial and parallel code
 * paths use this so that they observe identical tuple sets.  Never NULL:
 * GetTransactionSnapshot() always returns a snapshot or raises an error.
 */
Snapshot
pg_integrity_checksums_get_snapshot(void)
{
    /*
     * GetActiveSnapshot() does not return NULL when no snapshot is active:
     * it fails (an assertion or an error, depending on the build), so test
     * with ActiveSnapshotSet() first.
     */
    if (ActiveSnapshotSet())
        return GetActiveSnapshot();

    return GetTransactionSnapshot();
}

/*
 * pg_integrity_checksums_switch_to_owner - run user code as the table owner
 *
 * Logical index checksums evaluate index expressions and partial-index
 * predicates, which may call functions written by the table owner.  The
 * checksum functions are typically run by a superuser (the database-level
 * functions require it), so evaluating that code as the caller would let any
 * role that can create a table and an index run arbitrary SQL with the
 * caller's privileges.  Like REINDEX, ANALYZE and amcheck, switch to the
 * owner of the table in a security-restricted operation, and open a GUC nest
 * level so that SET commands in the user code are undone afterwards.  On
 * PostgreSQL 17 and later the search_path is also restricted, as the server
 * does for its own maintenance operations.
 *
 * Privilege checks must happen before the switch, as the calling user.  The
 * switch is undone by pg_integrity_checksums_restore_user(); on error,
 * (sub)transaction abort restores the user and the GUC state.  Parallel
 * workers started while the switch is active inherit the owner identity, the
 * security context and the GUC values from the leader.
 */
void
pg_integrity_checksums_switch_to_owner(Oid relid, ChecksumOwnerContext *ctx)
{
    HeapTuple   tuple;
    Oid         owner;

    tuple = SearchSysCache1(RELOID, ObjectIdGetDatum(relid));
    if (!HeapTupleIsValid(tuple))
        elog(ERROR, "cache lookup failed for relation %u", relid);
    owner = ((Form_pg_class) GETSTRUCT(tuple))->relowner;
    ReleaseSysCache(tuple);

    GetUserIdAndSecContext(&ctx->save_userid, &ctx->save_sec_context);
    SetUserIdAndSecContext(owner,
                           ctx->save_sec_context | SECURITY_RESTRICTED_OPERATION);
    ctx->save_nestlevel = NewGUCNestLevel();
#if PG_VERSION_NUM >= 170000
    RestrictSearchPath();
#endif
}

/*
 * pg_integrity_checksums_restore_user - undo pg_integrity_checksums_switch_to_owner()
 */
void
pg_integrity_checksums_restore_user(ChecksumOwnerContext *ctx)
{
    AtEOXact_GUC(false, ctx->save_nestlevel);
    SetUserIdAndSecContext(ctx->save_userid, ctx->save_sec_context);
}

/*
 * pg_integrity_checksums_begin_srf - set up a materialized set-returning
 * function result
 *
 * Returns the tuplestore to fill and its descriptor (the function's declared
 * result type).  InitMaterializedSRF() only exists from PostgreSQL 15 on.
 */
Tuplestorestate *
pg_integrity_checksums_begin_srf(FunctionCallInfo fcinfo, TupleDesc *resultdesc)
{
    ReturnSetInfo *rsinfo = (ReturnSetInfo *) fcinfo->resultinfo;
    MemoryContext oldcontext;
    Tuplestorestate *store;
    TupleDesc   tupdesc;

    if (rsinfo == NULL || !IsA(rsinfo, ReturnSetInfo))
        ereport(ERROR,
                (errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
                 errmsg("set-valued function called in context that cannot accept a set")));
    if (!(rsinfo->allowedModes & SFRM_Materialize))
        ereport(ERROR,
                (errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
                 errmsg("materialize mode required, but it is not allowed in this context")));

    if (get_call_result_type(fcinfo, NULL, &tupdesc) != TYPEFUNC_COMPOSITE)
        elog(ERROR, "return type must be a row type");

    oldcontext = MemoryContextSwitchTo(rsinfo->econtext->ecxt_per_query_memory);
    tupdesc = CreateTupleDescCopy(tupdesc);
    store = tuplestore_begin_heap(true, false, work_mem);
    rsinfo->returnMode = SFRM_Materialize;
    rsinfo->setResult = store;
    rsinfo->setDesc = tupdesc;
    MemoryContextSwitchTo(oldcontext);

    *resultdesc = tupdesc;
    return store;
}
