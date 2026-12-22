/*-------------------------------------------------------------------------
 *
 * checksum_database.c
 *    Whole-database checksum enumeration and SQL entry points
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"
#include "fmgr.h"
#include "access/genam.h"
#include "access/heapam.h"
#include "access/parallel.h"
#include "access/xlog.h"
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
#include "checksum_parallel.h"
#include "checksum_relation.h"
#include "checksum_database.h"
#include "checksum_progress.h"

/*-------------------------------------------------------------------------
 * Database checksums (physical and logical)
 *-------------------------------------------------------------------------
 */

/*
 * DatabaseRelationName - qualified name of a relation, as of the scan snapshot
 */
typedef struct DatabaseRelationName
{
    Oid         reloid;
    NameData    nspname;
    NameData    relname;
} DatabaseRelationName;

/*
 * DatabaseRelations - per-relation outcome of a database scan
 *
 * items holds every relation the scan considered, with the status and
 * checksum recorded for it; names is sorted by OID.
 */
typedef struct DatabaseRelations
{
    ChecksumRelationItem *items;
    uint32      nitems;
    DatabaseRelationName *names;
    uint32      nnames;
} DatabaseRelations;

/*
 * DatabaseScanOptions - which relations a database checksum covers, and how
 *
 * include_toast only applies to physical scans and include_sequences only
 * to logical ones; filter, when not NULL, is a sorted array of nfilter
 * relation OIDs to limit the scan to.
 */
typedef struct DatabaseScanOptions
{
    bool        physical;
    bool        include_system;
    bool        include_toast;
    bool        include_indexes;
    bool        include_sequences;
    ChecksumAlgo algo;
    const Oid  *filter;
    int         nfilter;
} DatabaseScanOptions;

static int
oid_cmp_local(const void *a, const void *b)
{
    Oid         oa = *(const Oid *) a;
    Oid         ob = *(const Oid *) b;

    if (oa != ob)
        return oa < ob ? -1 : 1;
    return 0;
}

static int
relation_name_cmp(const void *a, const void *b)
{
    return oid_cmp_local(&((const DatabaseRelationName *) a)->reloid,
                         &((const DatabaseRelationName *) b)->reloid);
}

/*
 * system_toast_relations - TOAST relations of the system schemas' tables
 *
 * Returns their OIDs, sorted.  pg_class has no link from a TOAST relation to
 * its table, so they are collected from the tables.
 */
static Oid *
system_toast_relations(Oid infoschema_nsp, Snapshot snapshot, int *ntoast)
{
    Relation    pg_class_rel;
    SysScanDesc scan;
    HeapTuple   tuple;
    int         capacity = 64;
    int         n = 0;
    Oid        *oids = palloc(capacity * sizeof(Oid));

    pg_class_rel = table_open(RelationRelationId, AccessShareLock);
    scan = systable_beginscan(pg_class_rel, InvalidOid, false, snapshot,
                              0, NULL);
    while ((tuple = systable_getnext(scan)) != NULL)
    {
        Form_pg_class form = (Form_pg_class) GETSTRUCT(tuple);

        if (!OidIsValid(form->reltoastrelid) ||
            (form->relnamespace != PG_CATALOG_NAMESPACE &&
             (!OidIsValid(infoschema_nsp) ||
              form->relnamespace != infoschema_nsp)))
            continue;

        if (n >= capacity)
        {
            capacity *= 2;
            oids = repalloc(oids, capacity * sizeof(Oid));
        }
        oids[n++] = form->reltoastrelid;
    }
    systable_endscan(scan);
    table_close(pg_class_rel, AccessShareLock);

    if (n > 1)
        qsort(oids, n, sizeof(Oid), oid_cmp_local);

    *ntoast = n;
    return oids;
}

/*
 * index_table_is_populated - can the table of an index be read?
 *
 * False only for an index of a materialized view that is not populated.
 */
static bool
index_table_is_populated(Oid indexoid)
{
    Oid         heapoid = IndexGetRelation(indexoid, true);
    HeapTuple   tuple = SearchSysCache1(RELOID, ObjectIdGetDatum(heapoid));
    bool        populated = true;

    if (HeapTupleIsValid(tuple))
    {
        populated = ((Form_pg_class) GETSTRUCT(tuple))->relispopulated;
        ReleaseSysCache(tuple);
    }
    return populated;
}

/*
 * collect_database_items - the relations a database checksum covers
 *
 * Scans pg_class with the statement snapshot and returns the relations that
 * "opts" selects, in pg_class order, with *nitems_out set to their number.
 * When "out" is not NULL, their names as the snapshot sees them are stored
 * in it, sorted by OID.
 */
static ChecksumRelationItem *
collect_database_items(const DatabaseScanOptions *opts, Snapshot snapshot,
                       uint32 *nitems_out, DatabaseRelations *out)
{
    Relation    pg_class_rel;
    SysScanDesc scan;
    HeapTuple   classTuple;
    ChecksumRelationItem *items;
    uint32      nitems = 0;
    uint32      capacity = 64;
    Oid         infoschema_nsp;
    Oid        *system_toast = NULL;
    int         nsystem_toast = 0;

    /*
     * information_schema is created by initdb, like pg_catalog, and is not
     * part of what pg_dump restores.  Its tables hold the server version
     * (sql_implementation_info) and the features of the release
     * (sql_features), so including them made the checksum of the same data
     * differ between clusters of different PostgreSQL versions.  It is a
     * system schema: only include_system brings it in.
     */
    infoschema_nsp = get_namespace_oid("information_schema", true);

    if (opts->physical && opts->include_toast && !opts->include_system)
        system_toast = system_toast_relations(infoschema_nsp, snapshot,
                                              &nsystem_toast);

    items = (ChecksumRelationItem *) palloc(capacity * sizeof(ChecksumRelationItem));
    if (out != NULL)
        out->names = (DatabaseRelationName *)
            palloc(capacity * sizeof(DatabaseRelationName));

    pg_class_rel = table_open(RelationRelationId, AccessShareLock);

    /*
     * A sequential catalog scan with the statement snapshot.  The
     * systable_beginscan() signature is the same on every supported release,
     * unlike table_beginscan(), which gained an argument in PostgreSQL 19.
     */
    scan = systable_beginscan(pg_class_rel, InvalidOid, false, snapshot,
                              0, NULL);

    while ((classTuple = systable_getnext(scan)) != NULL)
    {
        Form_pg_class classForm = (Form_pg_class) GETSTRUCT(classTuple);
        Oid         relid = classForm->oid;
        Oid         relnamespace = classForm->relnamespace;
        char        relkind = classForm->relkind;

        /*
         * Temporary relations are session-local: they are not part of the
         * persistent database, other sessions must not read them, and a
         * parallel worker is not allowed to touch them at all. Skipping them
         * keeps the database checksum stable and independent of the calling
         * session's temporary objects.
         */
        if (isAnyTempNamespace(relnamespace))
            continue;

        /*
         * Shared catalogs belong to the cluster rather than to this
         * database.  They are deliberately not part of a per-database
         * checksum, even when include_system is true.
         */
        if (classForm->relisshared)
            continue;

        /*
         * TOAST relations use a tuple format of their own.  A physical
         * checksum can hash their raw pages; a logical checksum already
         * covers the toast content when the parent table detoasts it.
         * The TOAST relations of system tables, and their indexes, follow
         * include_system like their tables.
         */
        if (relnamespace == PG_TOAST_NAMESPACE)
        {
            Oid         toastoid = relid;

            if (!opts->physical || !opts->include_toast)
                continue;
            if (relkind == RELKIND_INDEX)
                toastoid = IndexGetRelation(relid, true);
            if (nsystem_toast > 0 &&
                bsearch(&toastoid, system_toast, nsystem_toast, sizeof(Oid),
                        oid_cmp_local) != NULL)
                continue;
        }
        else if (!opts->include_system &&
                 (relnamespace == PG_CATALOG_NAMESPACE ||
                  (OidIsValid(infoschema_nsp) && relnamespace == infoschema_nsp)))
            continue;

        /*
         * Sequences have a logical checksum only (their definition and
         * state).  An unlogged sequence has no state on a standby: it is
         * left out there, like setval() cannot read it either.
         */
        if (relkind == RELKIND_SEQUENCE)
        {
            if (opts->physical || !opts->include_sequences)
                continue;
            if (classForm->relpersistence == RELPERSISTENCE_UNLOGGED &&
                RecoveryInProgress())
                continue;
        }
        /* Skip other non-table/index relations */
        else if (relkind != RELKIND_RELATION &&
                 relkind != RELKIND_INDEX &&
                 relkind != RELKIND_MATVIEW &&
                 relkind != RELKIND_TOASTVALUE)
            continue;

        if (!opts->include_indexes && relkind == RELKIND_INDEX)
            continue;

        /* Optional relation list (sorted by the caller). */
        if (opts->filter != NULL &&
            bsearch(&relid, opts->filter, opts->nfilter, sizeof(Oid),
                    oid_cmp_local) == NULL)
            continue;

        /*
         * A materialized view that is not populated has no content, which is
         * a normal state (WITH NO DATA) and no reason to fail a strict scan.
         * Its indexes have none either, but their own flag is always set.
         */
        if (!opts->physical &&
            !(relkind == RELKIND_INDEX ? index_table_is_populated(relid)
              : classForm->relispopulated))
            continue;

        if (nitems >= capacity)
        {
            capacity *= 2;
            items = (ChecksumRelationItem *)
                repalloc(items, capacity * sizeof(ChecksumRelationItem));
            if (out != NULL)
                out->names = (DatabaseRelationName *)
                    repalloc(out->names, capacity * sizeof(DatabaseRelationName));
        }

        items[nitems].reloid = relid;
        items[nitems].relkind = relkind;
        items[nitems].group_size = 1;
        items[nitems].status = CHECKSUM_REL_PENDING;
        items[nitems].sqlerrcode = 0;
        items[nitems].checksum = 0;

        /*
         * Remember the name as the scan snapshot sees it: the relation can
         * be renamed or dropped once its lock is released.
         */
        if (out != NULL)
        {
            DatabaseRelationName *name = &out->names[nitems];
            char       *nspname = get_namespace_name(relnamespace);

            name->reloid = relid;
            namestrcpy(&name->relname, NameStr(classForm->relname));
            namestrcpy(&name->nspname, nspname ? nspname : "");
            if (nspname != NULL)
                pfree(nspname);
        }

        nitems++;

        CHECK_FOR_INTERRUPTS();
    }

    systable_endscan(scan);
    table_close(pg_class_rel, AccessShareLock);

    if (out != NULL)
    {
        out->nnames = nitems;
        if (nitems > 1)
            qsort(out->names, nitems, sizeof(DatabaseRelationName),
                  relation_name_cmp);
    }

    *nitems_out = nitems;
    return items;
}

/*
 * Relations below this many blocks (32 MB) are never split between the
 * participants of a parallel database scan: starting workers for each would
 * cost more than an uneven share.
 */
#define DATABASE_SPLIT_MIN_BLOCKS 4096

/*
 * relation_scan_blocks - blocks read to checksum one relation of the scan
 *
 * A logical index checksum reads the index's table, and a logical table
 * checksum its TOAST values too.  Only used to balance the work, so 0
 * (unknown) is a valid answer: for a sequence, a relation that is locked,
 * dropped or cannot be read.  The scan itself then waits for the lock or
 * reports the problem, naming the relation.
 *
 * Sets *locked when the lock is not available now.
 */
static uint64
relation_scan_blocks(const ChecksumRelationItem *item, bool physical,
                     bool *locked)
{
    MemoryContext oldcontext = CurrentMemoryContext;
    ResourceOwner oldowner = CurrentResourceOwner;
    volatile uint64 nblocks = 0;

    *locked = false;
    if (item->relkind == RELKIND_SEQUENCE)
        return 0;

    BeginInternalSubTransaction(NULL);
    MemoryContextSwitchTo(oldcontext);

    PG_TRY();
    {
        Oid         relid = item->reloid;

        if (!physical && item->relkind == RELKIND_INDEX)
            relid = IndexGetRelation(relid, true);

        if (!OidIsValid(relid))
        {
            /* Dropped: the scan reports it. */
        }
        else if (!ConditionalLockRelationOid(relid, AccessShareLock))
            *locked = true;
        else
        {
            if (SearchSysCacheExists1(RELOID, ObjectIdGetDatum(relid)))
            {
                Relation    rel = relation_open(relid, NoLock);

                nblocks = RelationGetNumberOfBlocks(rel);
                if (!physical && item->relkind != RELKIND_INDEX)
                    nblocks += pg_integrity_checksums_toast_blocks(rel);
                relation_close(rel, NoLock);
            }
            UnlockRelationOid(relid, AccessShareLock);
        }

        ReleaseCurrentSubTransaction();
        MemoryContextSwitchTo(oldcontext);
        CurrentResourceOwner = oldowner;
    }
    PG_CATCH();
    {
        int         sqlerrcode = geterrcode();

        if (is_fatal_scan_error(sqlerrcode))
            PG_RE_THROW();

        MemoryContextSwitchTo(oldcontext);
        if (sqlerrcode == ERRCODE_QUERY_CANCELED)
        {
            ErrorData  *edata = CopyErrorData();

            FlushErrorState();
            RollbackAndReleaseCurrentSubTransaction();
            MemoryContextSwitchTo(oldcontext);
            CurrentResourceOwner = oldowner;
            ReThrowError(edata);
        }
        FlushErrorState();
        RollbackAndReleaseCurrentSubTransaction();
        MemoryContextSwitchTo(oldcontext);
        CurrentResourceOwner = oldowner;
        nblocks = 0;
    }
    PG_END_TRY();

    return nblocks;
}

/* A relation of the scan and its size, for take_leader_items() */
typedef struct RelationSize
{
    uint32      item;
    uint64      blocks;
} RelationSize;

/* Largest first */
static int
relation_size_cmp(const void *a, const void *b)
{
    const RelationSize *ra = (const RelationSize *) a;
    const RelationSize *rb = (const RelationSize *) b;

    if (ra->blocks != rb->blocks)
        return ra->blocks > rb->blocks ? -1 : 1;
    return ra->item < rb->item ? -1 : 1;
}

/*
 * take_leader_items - relations that a parallel scan leaves to the leader
 *
 * Moves three kinds of relations from items to leader_items and returns their
 * number; *nitems becomes the number of those left.  The leader computes
 * them outside parallel mode, one after the other.
 *
 *  - Indexes whose expressions or predicate call functions that are not
 *    PARALLEL SAFE.  They cannot be evaluated in parallel mode, by the
 *    workers or by the leader.
 *  - Relations that are locked now.  A lock that times out in parallel mode
 *    ends the whole scan before PostgreSQL 17, also with strict = off; see
 *    lock_scan_relations().
 *  - Relations so large that the participant that got one would still be
 *    busy with it when the others have run out of work: more than half of an
 *    even share.  Outside parallel mode the scan of such a relation starts
 *    workers of its own, which split its blocks.
 *
 * The share is that of the relations still in the parallel scan: those taken
 * out are scanned after it and do not keep its participants busy.  So the
 * relations are looked at from the largest down, each against what is left.
 *
 * The aggregate does not depend on the order in which relations are folded
 * in.
 */
static uint32
take_leader_items(ChecksumRelationItem *items, uint32 *nitems, int workers,
                  bool physical, ChecksumRelationItem *leader_items)
{
    RelationSize *sizes = palloc(sizeof(RelationSize) * Max(*nitems, 1));
    bool       *leader = palloc0(sizeof(bool) * Max(*nitems, 1));
    uint64      left = 0;
    uint32      nsizes = 0;
    uint32      nleader = 0;
    uint32      nleft = 0;
    uint32      i;

    for (i = 0; i < *nitems; i++)
    {
        uint64      blocks;

        CHECK_FOR_INTERRUPTS();

        if (!physical && items[i].relkind == RELKIND_INDEX &&
            !pg_index_oid_definition_parallel_safe(items[i].reloid))
        {
            leader[i] = true;
            continue;
        }

        blocks = relation_scan_blocks(&items[i], physical, &leader[i]);
        if (leader[i])
            continue;

        sizes[nsizes].item = i;
        sizes[nsizes].blocks = blocks;
        left += blocks;
        nsizes++;
    }

    if (nsizes > 1)
        qsort(sizes, nsizes, sizeof(RelationSize), relation_size_cmp);

    /* Once a relation stays, so do the smaller ones after it. */
    for (i = 0; i < nsizes; i++)
    {
        if (sizes[i].blocks < DATABASE_SPLIT_MIN_BLOCKS ||
            sizes[i].blocks * 2 * (uint64) (workers + 1) <= left)
            break;
        leader[sizes[i].item] = true;
        left -= sizes[i].blocks;
    }

    for (i = 0; i < *nitems; i++)
    {
        if (leader[i])
            leader_items[nleader++] = items[i];
        else
            items[nleft++] = items[i];
    }

    pfree(sizes);
    pfree(leader);
    *nitems = nleft;
    return nleader;
}

/*
 * compute_database_checksum_internal - core database checksum calculation
 *
 * Collects the relations of the database that "opts" selects, as the
 * statement snapshot sees them, and folds their checksums into one
 * order-independent aggregate, serially or with parallel workers.  A
 * relation without a usable checksum fails the call in strict mode and is
 * skipped (and counted) otherwise.
 *
 * EXECUTE on the SQL functions is revoked from PUBLIC; a role that was
 * granted it also needs SELECT on every relation it scans, which
 * compute_database_item() checks (superusers read everything).
 *
 * When "out" is not NULL the per-relation outcomes and names are returned
 * through it, for the set-returning functions.  The result is a digest of
 * the width of opts->algo (physical checksums: always 64 bits).
 */
static uint64
compute_database_checksum_internal(const DatabaseScanOptions *opts,
                                   DatabaseRelations *out)
{
    ChecksumRelationItem *items;
    ChecksumRelationItem *leader_items;
    uint32      nitems;
    ChecksumAggregate agg;
    uint32      skipped = 0;
    int         workers;
    uint32      nleader = 0;
    bool        progress_started;

    if (opts->physical)
        checksum_agg_init(&agg, CHECKSUM_AGG_XOR64);
    else
        checksum_agg_init_logical(&agg, opts->algo);

    items = collect_database_items(opts, pg_integrity_checksums_get_snapshot(),
                                   &nitems, out);

    progress_started = checksum_progress_begin_database(nitems);

    /* What a parallel scan leaves to the leader; see take_leader_items(). */
    leader_items = (ChecksumRelationItem *)
        palloc(Max(nitems, 1) * sizeof(ChecksumRelationItem));

    workers = pg_integrity_checksums_worker_count();

    /*
     * A logical index checksum is computed from the heap, so a serial scan
     * reads each table once for itself and all of its indexes instead of
     * once per relation.  A parallel scan hands out whole relations (all but
     * the largest), and grouping would give one participant a table together
     * with all of its indexes; there the per-relation split balances the work
     * better.
     */
    if (!opts->physical && opts->include_indexes && workers < 1)
        group_database_items(items, nitems);

    if (workers < 1)
        compute_database_items(items, 0, nitems, opts->physical, opts->algo,
                               &agg, &skipped);
    else
    {
        nleader = take_leader_items(items, &nitems, workers, opts->physical,
                                    leader_items);

        if (nitems > 0)
        {
            pg_integrity_checksums_parallel_scan_database(opts->physical,
                                                          items, nitems,
                                                          Min(workers, (int) nitems),
                                                          opts->algo, &agg,
                                                          &skipped);
            checksum_progress_parallel_relations_done(nitems);
        }

        compute_database_items(leader_items, 0, nleader, opts->physical,
                               opts->algo, &agg, &skipped);
    }

    if (out != NULL)
    {
        /* What the leader computed alone follows the others. */
        if (nleader > 0)
        {
            items = (ChecksumRelationItem *)
                repalloc(items, (nitems + nleader) * sizeof(ChecksumRelationItem));
            memcpy(items + nitems, leader_items,
                   nleader * sizeof(ChecksumRelationItem));
        }
        out->items = items;
        out->nitems = nitems + nleader;
    }
    else
        pfree(items);
    pfree(leader_items);

    /*
     * The per-relation functions report every skipped relation in their
     * result, so the summary warning is only for the aggregate functions.
     */
    checksum_progress_end_database(progress_started);

    if (skipped > 0 && out == NULL)
        ereport(WARNING,
                (errmsg("database checksum skipped %u relation(s)", skipped),
                 errhint("Set pg_integrity_checksums.strict = on to fail with the reason for the first skipped relation, or inspect the server log.")));

    return checksum_agg_finalize(&agg);
}

/*
 * pg_database_physical_checksum - SQL function for physical database checksums
 *
 * Public interface for computing physical database checksums.
 * Requires EXECUTE and SELECT on every relation scanned; see
 * compute_database_checksum_internal().
 *
 * Parameters:
 *   include_system: Include system catalogs (pg_catalog and
 *                   information_schema) in checksum
 *   include_toast: Include TOAST tables in checksum
 */
PG_FUNCTION_INFO_V1(pg_database_physical_checksum);

Datum
pg_database_physical_checksum(PG_FUNCTION_ARGS)
{
    DatabaseScanOptions opts = {
        .physical = true,
        .include_indexes = true,
        .algo = CHECKSUM_ALGO_FNV32
    };

    if (PG_NARGS() >= 1)
        opts.include_system = PG_GETARG_BOOL(0);
    if (PG_NARGS() >= 2)
        opts.include_toast = PG_GETARG_BOOL(1);

    PG_RETURN_INT64((int64) compute_database_checksum_internal(&opts, NULL));
}

/*
 * pg_database_logical_checksum - SQL function for logical database checksums
 *
 * Public interface for computing logical database checksums.
 * Requires EXECUTE and SELECT on every relation scanned.  There is no
 * primary-key requirement.
 */
PG_FUNCTION_INFO_V1(pg_database_logical_checksum);

Datum
pg_database_logical_checksum(PG_FUNCTION_ARGS)
{
    DatabaseScanOptions opts = {
        .include_indexes = true,
        .algo = CHECKSUM_ALGO_FNV32
    };

    /*
     * The optional parameters.  The SQL definition before 2.10.0 has no
     * include_sequences argument: until ALTER EXTENSION UPDATE it keeps
     * leaving sequences out, so the values it returns do not change.
     */
    if (PG_NARGS() >= 1)
        opts.include_system = PG_GETARG_BOOL(0);
    if (PG_NARGS() >= 2)
        opts.include_indexes = PG_GETARG_BOOL(1);
    if (PG_NARGS() >= 3)
        opts.include_sequences = PG_GETARG_BOOL(2);

    PG_RETURN_INT64((int64) compute_database_checksum_internal(&opts, NULL));
}

/*
 * pg_database_logical_checksum_algo - generic logical database checksum
 */
PG_FUNCTION_INFO_V1(pg_database_logical_checksum_algo);

Datum
pg_database_logical_checksum_algo(PG_FUNCTION_ARGS)
{
    DatabaseScanOptions opts = {
        .include_indexes = true
    };
    uint64      db_checksum;

    if (PG_NARGS() >= 1)
        opts.include_system = PG_GETARG_BOOL(0);
    if (PG_NARGS() >= 2)
        opts.include_indexes = PG_GETARG_BOOL(1);
    opts.algo = checksum_algorithm(PG_GETARG_TEXT_PP(2));
    /* No such argument before 2.10.0; see pg_database_logical_checksum(). */
    if (PG_NARGS() >= 4)
        opts.include_sequences = PG_GETARG_BOOL(3);

    db_checksum = compute_database_checksum_internal(&opts, NULL);

    PG_RETURN_BYTEA_P(checksum_bytea(db_checksum,
                                     checksum_algo_len(opts.algo)));
}

/*
 * pg_database_physical_checksum_algo - generic physical database checksum
 */
PG_FUNCTION_INFO_V1(pg_database_physical_checksum_algo);

Datum
pg_database_physical_checksum_algo(PG_FUNCTION_ARGS)
{
    DatabaseScanOptions opts = {
        .physical = true,
        .include_indexes = true
    };

    if (PG_NARGS() >= 1)
        opts.include_system = PG_GETARG_BOOL(0);
    if (PG_NARGS() >= 2)
        opts.include_toast = PG_GETARG_BOOL(1);
    opts.algo = checksum_algorithm(PG_GETARG_TEXT_PP(2));

    PG_RETURN_BYTEA_P(checksum_bytea(compute_database_checksum_internal(&opts,
                                                                        NULL),
                                     8));
}

/*-------------------------------------------------------------------------
 * Per-relation database checksums
 *-------------------------------------------------------------------------
 */

/* Output columns of pg_database_{logical,physical}_checksums. */
#define DATABASE_CHECKSUMS_COLS 7

typedef struct DatabaseChecksumRow
{
    ChecksumRelationItem *item;
    DatabaseRelationName *name;
} DatabaseChecksumRow;

static int
database_checksum_row_cmp(const void *a, const void *b)
{
    const DatabaseChecksumRow *ra = (const DatabaseChecksumRow *) a;
    const DatabaseChecksumRow *rb = (const DatabaseChecksumRow *) b;
    int         cmp;

    cmp = strcmp(NameStr(ra->name->nspname), NameStr(rb->name->nspname));
    if (cmp != 0)
        return cmp;
    cmp = strcmp(NameStr(ra->name->relname), NameStr(rb->name->relname));
    if (cmp != 0)
        return cmp;
    return oid_cmp_local(&ra->item->reloid, &rb->item->reloid);
}

/*
 * relation_checksum_width - digest width of a relation checksum
 *
 * The same width as the per-relation function with an algorithm argument
 * returns for the relation, so the value can be compared with it directly:
 * physical table (and TOAST) checksums are always 8 bytes, everything else
 * is 4 bytes for a 32-bit algorithm and 8 bytes for a 64-bit one.
 */
static int
relation_checksum_width(char relkind, bool physical, ChecksumAlgo algo)
{
    if (!checksum_algo_is32(algo))
        return 8;
    if (physical && relkind != RELKIND_INDEX)
        return 8;
    return 4;
}

/*
 * database_checksums_srf - common body of the per-relation functions
 *
 * Arguments: include_system, include_indexes (logical) or include_toast
 * (physical), relations regclass[] (NULL for every relation), algorithm, and
 * for logical scans include_sequences.
 * Returns one row per relation of the scan: the same relations, checksums
 * and snapshot as the aggregate database function with the same options.
 */
static Datum
database_checksums_srf(FunctionCallInfo fcinfo, bool physical)
{
    ReturnSetInfo *rsinfo = (ReturnSetInfo *) fcinfo->resultinfo;
    TupleDesc   tupdesc;
    Tuplestorestate *tupstore;
    MemoryContext oldcontext;
    bool        include_system;
    bool        include_flag;
    bool        include_sequences = false;
    ChecksumAlgo algo;
    Oid        *filter = NULL;
    int         nfilter = 0;
    DatabaseScanOptions opts;
    DatabaseRelations rels;
    DatabaseChecksumRow *rows;
    uint32      nrows = 0;
    uint32      i;

    if (rsinfo == NULL || !IsA(rsinfo, ReturnSetInfo))
        ereport(ERROR,
                (errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
                 errmsg("set-valued function called in context that cannot accept a set")));
    if (!(rsinfo->allowedModes & SFRM_Materialize))
        ereport(ERROR,
                (errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
                 errmsg("materialize mode required, but it is not allowed in this context")));

    if (PG_ARGISNULL(0) || PG_ARGISNULL(1) || PG_ARGISNULL(3) ||
        (PG_NARGS() >= 5 && PG_ARGISNULL(4)))
        ereport(ERROR,
                (errcode(ERRCODE_NULL_VALUE_NOT_ALLOWED),
                 errmsg("only the relations argument can be NULL")));

    include_system = PG_GETARG_BOOL(0);
    include_flag = PG_GETARG_BOOL(1);
    algo = checksum_algorithm(PG_GETARG_TEXT_PP(3));
    /* Logical only, and no such argument before 2.10.0. */
    if (!physical && PG_NARGS() >= 5)
        include_sequences = PG_GETARG_BOOL(4);

    if (!PG_ARGISNULL(2))
    {
        ArrayType  *arr = PG_GETARG_ARRAYTYPE_P(2);
        Datum      *elems;
        bool       *elem_nulls;
        int         nelems;
        int         j;

        deconstruct_array(arr, REGCLASSOID, sizeof(Oid), true, 'i',
                          &elems, &elem_nulls, &nelems);

        filter = (Oid *) palloc(sizeof(Oid) * Max(nelems, 1));
        for (j = 0; j < nelems; j++)
        {
            if (!elem_nulls[j])
                filter[nfilter++] = DatumGetObjectId(elems[j]);
        }
        if (nfilter > 1)
            qsort(filter, nfilter, sizeof(Oid), oid_cmp_local);
    }

    if (get_call_result_type(fcinfo, NULL, &tupdesc) != TYPEFUNC_COMPOSITE)
        elog(ERROR, "return type must be a row type");

    oldcontext = MemoryContextSwitchTo(rsinfo->econtext->ecxt_per_query_memory);
    tupdesc = CreateTupleDescCopy(tupdesc);
    tupstore = tuplestore_begin_heap(true, false, work_mem);
    rsinfo->returnMode = SFRM_Materialize;
    rsinfo->setResult = tupstore;
    rsinfo->setDesc = tupdesc;
    MemoryContextSwitchTo(oldcontext);

    opts.physical = physical;
    opts.include_system = include_system;
    opts.include_toast = physical ? include_flag : false;
    opts.include_indexes = physical ? true : include_flag;
    opts.include_sequences = include_sequences;
    opts.algo = algo;
    opts.filter = filter;
    opts.nfilter = nfilter;

    memset(&rels, 0, sizeof(rels));
    (void) compute_database_checksum_internal(&opts, &rels);

    /* Rows in name order; relations dropped during the scan are left out. */
    rows = (DatabaseChecksumRow *) palloc(sizeof(DatabaseChecksumRow) *
                                          Max(rels.nitems, 1));
    for (i = 0; i < rels.nitems; i++)
    {
        ChecksumRelationItem *item = &rels.items[i];
        DatabaseRelationName *name;

        if (item->status == CHECKSUM_REL_PENDING)
            continue;

        name = bsearch(&item->reloid, rels.names, rels.nnames,
                       sizeof(DatabaseRelationName), relation_name_cmp);
        if (name == NULL)
            elog(ERROR, "relation %u missing from the database scan", item->reloid);

        rows[nrows].item = item;
        rows[nrows].name = name;
        nrows++;
    }
    if (nrows > 1)
        qsort(rows, nrows, sizeof(DatabaseChecksumRow),
              database_checksum_row_cmp);

    for (i = 0; i < nrows; i++)
    {
        ChecksumRelationItem *item = rows[i].item;
        Datum       values[DATABASE_CHECKSUMS_COLS];
        bool        nulls[DATABASE_CHECKSUMS_COLS];

        memset(nulls, 0, sizeof(nulls));

        values[0] = ObjectIdGetDatum(item->reloid);
        values[1] = NameGetDatum(&rows[i].name->nspname);
        values[2] = NameGetDatum(&rows[i].name->relname);
        values[3] = CharGetDatum(item->relkind);

        switch (item->status)
        {
            case CHECKSUM_REL_OK:
                values[4] = PointerGetDatum(checksum_bytea(item->checksum,
                                                           relation_checksum_width(item->relkind,
                                                                                   physical,
                                                                                   algo)));
                values[5] = CStringGetTextDatum("ok");
                nulls[6] = true;
                break;
            case CHECKSUM_REL_INVALID_INDEX:
            case CHECKSUM_REL_UNSUPPORTED:
                nulls[4] = true;
                values[5] = CStringGetTextDatum("skipped");
                values[6] = CStringGetTextDatum(skipped_status_reason(item->status));
                break;
            default:
                nulls[4] = true;
                values[5] = CStringGetTextDatum("error");
                values[6] = CStringGetTextDatum(psprintf("The checksum failed with SQLSTATE %s; the warning or the server log has the message",
                                                         unpack_sql_state(item->sqlerrcode)));
                break;
        }

        tuplestore_putvalues(tupstore, tupdesc, values, nulls);
    }

    return (Datum) 0;
}

/*
 * pg_database_logical_checksums - logical checksum of every relation
 */
PG_FUNCTION_INFO_V1(pg_database_logical_checksums);

Datum
pg_database_logical_checksums(PG_FUNCTION_ARGS)
{
    return database_checksums_srf(fcinfo, false);
}

/*
 * pg_database_physical_checksums - physical checksum of every relation
 */
PG_FUNCTION_INFO_V1(pg_database_physical_checksums);

Datum
pg_database_physical_checksums(PG_FUNCTION_ARGS)
{
    return database_checksums_srf(fcinfo, true);
}
