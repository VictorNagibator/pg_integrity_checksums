/*-------------------------------------------------------------------------
 *
 * checksum_database_relation.c
 *    Database checksums: one relation at a time, skipped relations, and the
 *    dispatch of a range of relations to the per-relation and grouped paths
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
#include "checksum_relation.h"
#include "checksum_database.h"
#include "checksum_validation.h"
#include "checksum_progress.h"

/*-------------------------------------------------------------------------
 * Database enumeration and aggregation
 *-------------------------------------------------------------------------
 */

/*
 * toast_parent_relid - the table that owns a TOAST relation
 *
 * A TOAST relation is named pg_toast_<OID of its table>, and keeps that name
 * when the table is rewritten (VACUUM FULL, CLUSTER).  The name is only a
 * hint: the table must point back to the TOAST relation, otherwise pg_class
 * is searched.  Returns InvalidOid if no table owns it.
 */
static Oid
toast_parent_relid(Oid toastoid)
{
    char       *relname = get_rel_name(toastoid);
    Oid         parent = InvalidOid;
    unsigned long hint;
    char        extra;
    Relation    pg_class_rel;
    SysScanDesc scan;
    HeapTuple   tuple;

    if (relname != NULL &&
        sscanf(relname, "pg_toast_%lu%c", &hint, &extra) == 1 &&
        hint <= PG_UINT32_MAX)
    {
        HeapTuple   parent_tuple = SearchSysCache1(RELOID,
                                                   ObjectIdGetDatum((Oid) hint));

        if (HeapTupleIsValid(parent_tuple))
        {
            if (((Form_pg_class) GETSTRUCT(parent_tuple))->reltoastrelid == toastoid)
                parent = (Oid) hint;
            ReleaseSysCache(parent_tuple);
        }
    }
    if (relname != NULL)
        pfree(relname);
    if (OidIsValid(parent))
        return parent;

    /* No usable name: there is no index on reltoastrelid, scan pg_class. */
    pg_class_rel = table_open(RelationRelationId, AccessShareLock);
    scan = systable_beginscan(pg_class_rel, InvalidOid, false, NULL, 0, NULL);
    while ((tuple = systable_getnext(scan)) != NULL)
    {
        Form_pg_class form = (Form_pg_class) GETSTRUCT(tuple);

        if (form->reltoastrelid == toastoid)
        {
            parent = form->oid;
            break;
        }
    }
    systable_endscan(scan);
    table_close(pg_class_rel, AccessShareLock);

    return parent;
}

/*
 * require_database_select - privilege check of one relation of the scan
 *
 * Superusers read everything.  Any other role that was granted EXECUTE on a
 * database function needs what the relation-level functions need: SELECT
 * on the table (for an index, on its table; for a TOAST relation, on the
 * table that owns it), and no row-level security in its way.  A checksum of a
 * relation the role cannot read would tell something about its content.
 */
static void
require_database_select(Oid relid, char relkind)
{
    if (superuser())
        return;

    if (relkind == RELKIND_TOASTVALUE)
    {
        Oid         parent = toast_parent_relid(relid);

        /* An orphaned TOAST relation: only a superuser may read it. */
        if (!OidIsValid(parent))
            ereport(ERROR,
                    (errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
                     errmsg("permission denied for TOAST relation with OID %u",
                            relid)));
        relid = parent;
    }

    pg_integrity_checksums_require_select(relid);
}

/*
 * compute_database_item - compute the checksum of one relation
 *
 * Sets *skip when the relation has no usable checksum (for example an
 * invalid index, an unsupported relation kind, a TOAST relation in logical
 * mode, or an unlogged sequence on a standby).
 */
static void
compute_database_item(Oid relid, char relkind, bool physical, ChecksumAlgo algo,
                      uint64 *rel_checksum, bool *skip)
{
    *rel_checksum = 0;
    *skip = false;

    /*
     * The caller holds a lock on the relation, so it exists.  The table and
     * index functions below are called without their own check, which would
     * require SELECT on a TOAST relation itself, and that has no grants.
     */
    require_database_select(relid, relkind);

    if (relkind == RELKIND_SEQUENCE)
    {
        bool        is_null = false;
        uint64      value;

        /* Only logical scans enumerate sequences. */
        Assert(!physical);
        value = pg_sequence_logical_checksum_calc(relid, algo, &is_null);
        if (is_null)
            *skip = true;
        else
            *rel_checksum = value;
    }
    else if (relkind == RELKIND_INDEX)
    {
        bool        is_null = false;
        uint64      value;

        if (physical)
            value = pg_index_physical_checksum_calc(relid, false, algo,
                                                    &is_null);
        else
            value = pg_index_logical_checksum_calc(relid, false, algo,
                                                   &is_null);

        if (is_null)
            *skip = true;
        else
            *rel_checksum = value;
    }
    else if (physical)
        *rel_checksum = pg_table_physical_checksum_calc(relid, false, false,
                                                        algo);
    else
    {
        bool        is_null = false;

        *rel_checksum = pg_table_logical_checksum_calc(relid, false, algo,
                                                       &is_null);
        if (is_null)
            *skip = true;
    }
}

/*
 * skipped_relation_status - why a relation has no usable checksum
 *
 * Only called for relations that compute_database_item() reported as skipped,
 * which is either an invalid index or a relation kind without a checksum for
 * the requested mode.  Returns CHECKSUM_REL_INVALID_INDEX or
 * CHECKSUM_REL_UNSUPPORTED.
 */
static uint8
skipped_relation_status(Oid relid)
{
    if (get_rel_relkind(relid) == RELKIND_INDEX)
    {
        HeapTuple   tuple = SearchSysCache1(INDEXRELID, ObjectIdGetDatum(relid));

        if (HeapTupleIsValid(tuple))
        {
            bool        valid = ((Form_pg_index) GETSTRUCT(tuple))->indisvalid;

            ReleaseSysCache(tuple);

            if (!valid)
                return CHECKSUM_REL_INVALID_INDEX;
        }
    }

    return CHECKSUM_REL_UNSUPPORTED;
}

/*
 * skipped_status_reason - human-readable reason for a skipped status
 */
const char *
skipped_status_reason(uint8 status)
{
    if (status == CHECKSUM_REL_INVALID_INDEX)
        return "The index is invalid and has no content to checksum";

    return "The relation kind or access method has no checksum in this mode";
}

/*
 * pg_integrity_checksums_report_skipped_relation - strict-mode error for skipped relation
 */
static void
pg_integrity_checksums_report_skipped_relation(Oid relid, uint8 status)
{
    char       *relname;

    if (!pg_integrity_checksums_strict)
        return;

    relname = get_rel_name(relid);

    ereport(ERROR,
            (errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
             errmsg("relation \"%s\" cannot be checksummed",
                    relname ? relname : "?"),
             errdetail("%s.", skipped_status_reason(status)),
             errhint("Set pg_integrity_checksums.strict = false to skip relations without a usable checksum.")));
}

/*
 * handle_skipped_relation - a relation has no usable checksum
 *
 * An error in strict mode; otherwise the relation is left out of the result,
 * marked with the reason, and counted, so the caller can report how many
 * were skipped.
 */
void
handle_skipped_relation(ChecksumRelationItem *item, uint32 *skipped)
{
    uint8       status = skipped_relation_status(item->reloid);

    pg_integrity_checksums_report_skipped_relation(item->reloid, status);

    item->status = status;
    item->checksum = 0;

    if (skipped != NULL)
        (*skipped)++;
}

/*
 * relation_identity_hash - portable identity of a relation
 *
 * A 64-bit FNV-1a hash of the schema name and the relation name.  A logical
 * database checksum must tell its relations apart: without an identity, the
 * per-relation checksums are summed anonymously, and moving rows between two
 * tables with the same row structure (or swapping their contents) does not
 * change the database checksum.  The OID would identify the relation too, but
 * it differs after a dump and restore, and the logical checksum must not; the
 * qualified name survives a restore.
 *
 * The caller holds a lock on the relation, so it cannot be dropped and its
 * pg_class row is visible.
 */
static uint64
relation_identity_hash(Oid relid)
{
    char       *relname = get_rel_name(relid);
    char       *nspname;
    uint64      hash;

    if (relname == NULL)
        elog(ERROR, "cache lookup failed for relation %u", relid);

    nspname = get_namespace_name(get_rel_namespace(relid));
    if (nspname == NULL)
        elog(ERROR, "cache lookup failed for namespace of relation %u", relid);

    /* The terminating NUL separates the two names unambiguously. */
    hash = fnv1a_64_hash(nspname, strlen(nspname) + 1, 0);
    hash = fnv1a_64_buf((const unsigned char *) relname, strlen(relname) + 1,
                        hash);

    pfree(nspname);
    pfree(relname);

    return hash;
}

/*
 * add_relation_result - fold one relation's checksum into the aggregate
 *
 * The accumulator is chosen by which pointer is set: logical_acc64 for
 * 64-bit logical scans, logical_acc for 32-bit logical scans, otherwise the
 * physical accumulator (which mixes in the relation OID).  Logical scans mix
 * in the qualified relation name instead; see relation_identity_hash().
 */
void
add_relation_result(ChecksumRelationItem *item, uint64 rel_checksum,
                    ChecksumAccum64 *acc, ChecksumLogicalAccum *logical_acc,
                    ChecksumLogicalAccum64 *logical_acc64)
{
    Oid         relid = item->reloid;

    item->status = CHECKSUM_REL_OK;
    item->checksum = rel_checksum;

    if (logical_acc64 != NULL)
        logical_accum_add64(logical_acc64,
                            combine_checksums_64(relation_identity_hash(relid),
                                                 rel_checksum));
    else if (logical_acc != NULL)
    {
        /*
         * The 32-bit accumulator takes a 32-bit item; fold the identity into
         * it the same way, so a 32-bit database checksum also changes when
         * rows move between tables.
         */
        uint64      item = combine_checksums_64(relation_identity_hash(relid),
                                                (uint64) (uint32) rel_checksum);

        logical_accum_add(logical_acc, (uint32) (item ^ (item >> 32)));
    }
    else
        checksum_accum64_add(acc, combine_checksums_64(rel_checksum,
                                                       (uint64) relid));
}

/*
 * is_fatal_scan_error - errors that are never caught and skipped
 *
 * Out-of-memory and shutdown errors are re-thrown immediately: the backend is
 * going away or cannot be trusted.
 */
bool
is_fatal_scan_error(int sqlerrcode)
{
    return sqlerrcode == ERRCODE_OUT_OF_MEMORY ||
        sqlerrcode == ERRCODE_ADMIN_SHUTDOWN ||
        sqlerrcode == ERRCODE_CRASH_SHUTDOWN ||
        sqlerrcode == ERRCODE_CANNOT_CONNECT_NOW;
}

/*
 * lock_relation_if_exists - lock a relation of the scan, unless it is gone
 *
 * The relations of a database scan are enumerated from pg_class with the
 * statement snapshot, without locks.  One that is dropped before the scan
 * reaches it can no longer be read, and opening it used to fail with "could
 * not open relation", which in strict mode (the default) aborted the whole
 * database checksum: a routine DROP TABLE in a busy database made nightly
 * checks fail at random.  Lock the relation first, then look it up: once the
 * lock is held it cannot be dropped any more, and acquiring the lock has
 * processed the invalidations of a drop that committed before.
 *
 * A dropped relation is not an error even in strict mode, because nothing is
 * hidden: it is not part of the database any more, and the checksum describes
 * the database without it.  A NOTICE says so.
 */
bool
lock_relation_if_exists(Oid relid)
{
    LockRelationOid(relid, AccessShareLock);

    if (SearchSysCacheExists1(RELOID, ObjectIdGetDatum(relid)))
        return true;

    UnlockRelationOid(relid, AccessShareLock);

    ereport(NOTICE,
            (errmsg("relation with OID %u was dropped during the database checksum and is not included",
                    relid)));
    return false;
}

/*
 * compute_database_relation_locked - checksum one relation, lock already held
 */
static void
compute_database_relation_locked(ChecksumRelationItem *item, bool physical,
                                 ChecksumAlgo algo, ChecksumAccum64 *acc,
                                 ChecksumLogicalAccum *logical_acc,
                                 ChecksumLogicalAccum64 *logical_acc64,
                                 uint32 *skipped)
{
    Oid         relid = item->reloid;
    char        relkind = item->relkind;
    uint64      rel_checksum = 0;
    bool        skip = false;
    MemoryContext oldcontext;
    ResourceOwner oldowner;

#if PG_VERSION_NUM < 170000
    /*
     * PostgreSQL 12-16 prohibit internal subtransactions while in parallel
     * mode.  The leader of a parallel database scan is in parallel mode too,
     * so neither the leader nor a worker can use the subtransaction-based
     * error recovery below.  Run the relation checksum directly; an error
     * then aborts the parallel scan.  There is no safe way to catch and
     * continue without a subtransaction.
     */
    if (IsInParallelMode())
    {
        compute_database_item(relid, relkind, physical, algo, &rel_checksum,
                              &skip);
        if (skip)
            handle_skipped_relation(item, skipped);
        else
            add_relation_result(item, rel_checksum, acc, logical_acc,
                                logical_acc64);
        return;
    }
#endif

    /*
     * Each relation is checksummed in an internal subtransaction.  If a
     * relation cannot be processed (dropped concurrently, corrupt,
     * unsupported, ...), the subtransaction rollback releases its locks and
     * buffer pins, and the scan can safely continue.  Catching an error
     * without a subtransaction would leave resources behind.
     */
    oldcontext = CurrentMemoryContext;
    oldowner = CurrentResourceOwner;

    BeginInternalSubTransaction(NULL);
    /* Run statements inside the caller's memory context */
    MemoryContextSwitchTo(oldcontext);

    PG_TRY();
    {
        compute_database_item(relid, relkind, physical, algo, &rel_checksum,
                              &skip);

        if (!skip)
            add_relation_result(item, rel_checksum, acc, logical_acc,
                                logical_acc64);

        /* Commit the inner transaction, return to outer xact context */
        ReleaseCurrentSubTransaction();
        MemoryContextSwitchTo(oldcontext);
        CurrentResourceOwner = oldowner;
    }
    PG_CATCH();
    {
        int         sqlerrcode = geterrcode();
        ErrorData  *edata;

        /*
         * For every error but the fatal ones the internal subtransaction is
         * rolled back first, because a caller (for example a PL/pgSQL
         * exception block) may catch the error and continue, and an open
         * child transaction would keep IsInParallelMode() true.  After the
         * rollback, strict mode and query cancellation re-throw the error;
         * any other error is reported as a warning and the relation is
         * skipped.
         */
        if (is_fatal_scan_error(sqlerrcode))
            PG_RE_THROW();

        /*
         * skip is not volatile, so its value is undefined after the longjmp;
         * the relation failed, it was not skipped.
         */
        skip = false;

        MemoryContextSwitchTo(oldcontext);
        edata = CopyErrorData();
        FlushErrorState();

        /* Abort the inner transaction */
        RollbackAndReleaseCurrentSubTransaction();
        MemoryContextSwitchTo(oldcontext);
        CurrentResourceOwner = oldowner;

        if (skipped != NULL)
            (*skipped)++;

        /*
         * The subtransaction is gone, so a status recorded inside it (the
         * item may already say ok) no longer holds.
         */
        item->status = CHECKSUM_REL_ERROR;
        item->sqlerrcode = sqlerrcode;
        item->checksum = 0;

        if (pg_integrity_checksums_strict || sqlerrcode == ERRCODE_QUERY_CANCELED)
        {
            /*
             * Name the relation: many errors (a missing file, a corrupt
             * page) do not say which relation the scan was working on.
             */
            if (sqlerrcode != ERRCODE_QUERY_CANCELED)
            {
                char       *relname = get_rel_name(relid);

                edata->context = psprintf("while computing the database checksum of relation \"%s\" (OID %u)%s%s",
                                          relname ? relname : "?", relid,
                                          edata->context ? "\n" : "",
                                          edata->context ? edata->context : "");
            }

            ReThrowError(edata);
        }

        /*
         * Parallel workers log to the server log; the leader emits a summary
         * warning when it folds the workers' results.
         */
        if (IsParallelWorker())
            elog(LOG,
                 "skipping relation %u while computing database checksum: %s",
                 relid, edata->message);
        else
            ereport(WARNING,
                    (errmsg("skipping relation %u while computing database checksum",
                            relid),
                     errdetail("%s", edata->message)));

        FreeErrorData(edata);
    }
    PG_END_TRY();

    /*
     * A relation without a usable checksum is an error in strict mode.  Raise
     * it here, after the subtransaction has been released, so it is an
     * ordinary error and not one caught by the handler above.
     */
    if (skip)
        handle_skipped_relation(item, skipped);
}

/*
 * compute_database_relation - checksum one relation of a database scan
 *
 * The lock only protects the relation from being dropped while it is
 * processed.  It is released afterwards: held until the end of the query, the
 * locks of a database with many relations would exhaust the shared lock table
 * (max_locks_per_transaction).
 */
void
compute_database_relation(ChecksumRelationItem *item, bool physical,
                          ChecksumAlgo algo, ChecksumAccum64 *acc,
                          ChecksumLogicalAccum *logical_acc,
                          ChecksumLogicalAccum64 *logical_acc64,
                          uint32 *skipped)
{
    Oid         heapoid = InvalidOid;

    /*
     * A logical index checksum reads the index's table: lock the table
     * before the index, or a concurrent DROP INDEX / DROP TABLE deadlocks
     * with the scan; see pg_integrity_checksums_lock_index_table().
     */
    if (!physical && item->relkind == RELKIND_INDEX)
        heapoid = pg_integrity_checksums_lock_index_table(item->reloid);

    if (lock_relation_if_exists(item->reloid))
    {
        compute_database_relation_locked(item, physical, algo, acc,
                                         logical_acc, logical_acc64, skipped);

        UnlockRelationOid(item->reloid, AccessShareLock);
    }

    if (OidIsValid(heapoid))
        UnlockRelationOid(heapoid, AccessShareLock);
}

/*
 * compute_database_items - database checksum over a range of relations
 *
 * Items with group_size 0 are covered by the head of their group, which may
 * lie outside [start, end): a parallel participant that claims such an item
 * has nothing to do.
 */
void
compute_database_items(ChecksumRelationItem *items, uint32 start, uint32 end,
                       bool physical, ChecksumAlgo algo, ChecksumAccum64 *acc,
                       ChecksumLogicalAccum *logical_acc,
                       ChecksumLogicalAccum64 *logical_acc64, uint32 *skipped)
{
    uint32      i;

    for (i = start; i < end; i++)
    {
        if (items[i].group_size == 0)
            continue;

        if (items[i].group_size > 1)
        {
            Assert(!physical);
            compute_database_group(&items[i], (int) items[i].group_size, algo,
                                   logical_acc, logical_acc64, skipped);
        }
        else
            compute_database_relation(&items[i], physical, algo, acc,
                                      logical_acc, logical_acc64, skipped);

        checksum_progress_relations_finished(items[i].group_size);

        CHECK_FOR_INTERRUPTS();
    }
}
