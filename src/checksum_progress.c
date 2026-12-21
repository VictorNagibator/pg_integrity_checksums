/*-------------------------------------------------------------------------
 *
 * checksum_progress.c
 *    Progress of long checksum scans
 *
 * PostgreSQL reports the progress of its own commands (VACUUM, COPY, ...)
 * in the st_progress_* fields of each backend's status entry, read by the
 * pg_stat_progress_* views.  An extension cannot add a view there, but it can
 * use the same fields under a command code of its own, which those views
 * ignore, and read them back like pg_stat_get_progress_info() does.  That
 * needs neither shared memory of its own nor shared_preload_libraries.
 *
 * Only the backend that runs the SQL function reports; parallel workers do
 * not, and the leader reports the blocks claimed by all participants, or the
 * relations that they must have finished.  A scan that runs inside another command that reports
 * progress (a checksum function called by COPY, say) does not report, so as
 * not to overwrite that command's progress.
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"
#include "fmgr.h"
#include "access/parallel.h"
#include "access/xact.h"
#include "catalog/pg_authid.h"
#include "commands/dbcommands.h"
#include "funcapi.h"
#include "miscadmin.h"
#include "pgstat.h"
#include "utils/acl.h"
#include "utils/builtins.h"
#include "utils/lsyscache.h"
#include "utils/rel.h"
#include "utils/tuplestore.h"
#if PG_VERSION_NUM >= 140000
#include "utils/backend_progress.h"
#include "utils/backend_status.h"
#endif

#include "checksum_internal.h"
#include "checksum_progress.h"

/*
 * The command code: outside the range of PostgreSQL's ProgressCommandType
 * values, which the pg_stat_progress_* views look for.
 */
#define CHECKSUM_PROGRESS_COMMAND ((ProgressCommandType) 64)

/* st_progress_param slots */
#define PROG_PHASE              0
#define PROG_RELID              1
#define PROG_BLOCKS_TOTAL       2
#define PROG_BLOCKS_DONE        3
#define PROG_RELATIONS_TOTAL    4
#define PROG_RELATIONS_DONE     5

#define PHASE_RELATION          1
#define PHASE_DATABASE          2

#if PG_VERSION_NUM < 140000
#define ROLE_PG_READ_ALL_STATS DEFAULT_ROLE_READ_ALL_STATS
#endif

/*
 * The database scan of this backend, if one is running.  An error that ends
 * the scan skips checksum_progress_end_database(), so the scan only counts for
 * the statement that started it, and until the subtransaction it runs in is
 * aborted: a PL/pgSQL exception block may catch the error, and a relation
 * scan that follows in the same statement is not part of the failed scan.
 */
static bool database_active = false;
static SubTransactionId database_subxact = InvalidSubTransactionId;
static bool database_callback_registered = false;
static TimestampTz database_statement = 0;
static int64 database_total = 0;
static int64 database_finished = 0;
static int64 database_claimed = 0;

#if PG_VERSION_NUM >= 140000

static bool
own_command_active(void)
{
    return MyBEEntry != NULL &&
        MyBEEntry->st_progress_command == CHECKSUM_PROGRESS_COMMAND;
}

static bool
can_start_command(void)
{
    return !IsParallelWorker() && MyBEEntry != NULL &&
        pgstat_track_activities &&
        MyBEEntry->st_progress_command == PROGRESS_COMMAND_INVALID;
}

static void
start_command(Oid relid)
{
    pgstat_progress_start_command(CHECKSUM_PROGRESS_COMMAND, relid);
}

static void
end_command(void)
{
    pgstat_progress_end_command();
}

#else

/*
 * Before PostgreSQL 14 MyBEEntry is private to pgstat.c, so the command is
 * tracked here.  A transaction or subtransaction abort ends any progress
 * command, so the callbacks forget it then.  No other progress command can
 * run a SQL function on these versions (COPY progress came in 14).
 */
static bool command_running = false;
static bool callbacks_registered = false;

static void
progress_xact_callback(XactEvent event, void *arg)
{
    command_running = false;
}

static void
progress_subxact_callback(SubXactEvent event, SubTransactionId mySubid,
                          SubTransactionId parentSubid, void *arg)
{
    if (event == SUBXACT_EVENT_ABORT_SUB)
        command_running = false;
}

static bool
own_command_active(void)
{
    return command_running;
}

static bool
can_start_command(void)
{
    return !IsParallelWorker() && pgstat_track_activities && !command_running;
}

static void
start_command(Oid relid)
{
    if (!callbacks_registered)
    {
        RegisterXactCallback(progress_xact_callback, NULL);
        RegisterSubXactCallback(progress_subxact_callback, NULL);
        callbacks_registered = true;
    }
    pgstat_progress_start_command(CHECKSUM_PROGRESS_COMMAND, relid);
    command_running = true;
}

static void
end_command(void)
{
    pgstat_progress_end_command();
    command_running = false;
}

#endif

static void
report_relations_done(void)
{
    int64       done = Max(database_finished, database_claimed);

    pgstat_progress_update_param(PROG_RELATIONS_DONE,
                                 Min(done, database_total));
}

/*
 * start_database_command - (re)start the command of a database scan
 *
 * The abort of a subtransaction ends the command too, and a database scan
 * runs every relation in one; after a relation failed (strict = off) the
 * command is started again with the totals kept here.
 */
static bool
start_database_command(void)
{
    if (!can_start_command())
        return false;

    start_command(InvalidOid);
    pgstat_progress_update_param(PROG_PHASE, PHASE_DATABASE);
    pgstat_progress_update_param(PROG_RELATIONS_TOTAL, database_total);
    report_relations_done();
    return true;
}

static void
database_subxact_callback(SubXactEvent event, SubTransactionId mySubid,
                          SubTransactionId parentSubid, void *arg)
{
    if (event == SUBXACT_EVENT_ABORT_SUB && mySubid == database_subxact)
        database_active = false;
}

static bool
database_scan_running(void)
{
    return database_active &&
        database_statement == GetCurrentStatementStartTimestamp();
}

static bool
ensure_command(void)
{
    if (own_command_active())
        return true;
    if (database_scan_running())
        return start_database_command();
    return false;
}

/*
 * checksum_progress_begin_relation - a block scan of rel starts
 *
 * Starts the command if no scan of this backend reports yet; returns true if
 * it did, and the caller then ends it with checksum_progress_end_relation().
 */
bool
checksum_progress_begin_relation(Relation rel, BlockNumber nblocks)
{
    bool        started = false;

    if (!ensure_command())
    {
        if (!can_start_command())
            return false;
        start_command(RelationGetRelid(rel));
        pgstat_progress_update_param(PROG_PHASE, PHASE_RELATION);
        started = true;
    }

    pgstat_progress_update_param(PROG_RELID, RelationGetRelid(rel));
    pgstat_progress_update_param(PROG_BLOCKS_TOTAL, nblocks);
    pgstat_progress_update_param(PROG_BLOCKS_DONE, 0);
    return started;
}

void
checksum_progress_blocks_done(uint64 done)
{
    if (own_command_active())
        pgstat_progress_update_param(PROG_BLOCKS_DONE, (int64) done);
}

void
checksum_progress_end_relation(bool started)
{
    if (started && own_command_active())
        end_command();
}

/*
 * checksum_progress_begin_database - a database scan of nrelations starts
 */
bool
checksum_progress_begin_database(uint32 nrelations)
{
    if (!database_callback_registered)
    {
        RegisterSubXactCallback(database_subxact_callback, NULL);
        database_callback_registered = true;
    }
    database_subxact = GetCurrentSubTransactionId();

    database_total = nrelations;
    database_finished = 0;
    database_claimed = 0;
    database_statement = GetCurrentStatementStartTimestamp();
    database_active = start_database_command();
    return database_active;
}

/* n relations (a table and its indexes count as several) are done */
void
checksum_progress_relations_finished(uint32 n)
{
    if (!database_scan_running())
        return;
    database_finished += n;
    if (ensure_command())
        report_relations_done();
}

/*
 * a parallel scan has handed out this many relations
 *
 * Called by the leader, which is not working on one of them.  Each worker
 * has at most one unfinished relation, so the others are done.
 */
void
checksum_progress_relations_claimed(uint32 claimed, int workers)
{
    if (!database_scan_running())
        return;
    database_claimed = Max((int64) claimed - workers, 0);
    if (ensure_command())
        report_relations_done();
}

/*
 * the n relations of the parallel part of a database scan are done
 *
 * The leader counted only its own share as finished.  Relations it computes
 * from here on add to all of them.
 */
void
checksum_progress_parallel_relations_done(uint32 n)
{
    if (!database_scan_running())
        return;
    database_finished = n;
    database_claimed = 0;
    if (ensure_command())
        report_relations_done();
}

void
checksum_progress_end_database(bool started)
{
    database_active = false;
    if (started && own_command_active())
        end_command();
}

/*
 * pg_integrity_checksums_progress - the checksum scans running now
 *
 * One row per backend that runs one, as pg_stat_progress_* views show their
 * commands.  Other roles' scans show pid and database only, unless the
 * caller has the privileges of that role or of pg_read_all_stats.
 */
#define PROGRESS_COLS 9

PG_FUNCTION_INFO_V1(pg_integrity_checksums_progress);

Datum
pg_integrity_checksums_progress(PG_FUNCTION_ARGS)
{
    ReturnSetInfo *rsinfo = (ReturnSetInfo *) fcinfo->resultinfo;
    TupleDesc   tupdesc;
    Tuplestorestate *tupstore;
    MemoryContext oldcontext;
    int         num_backends;
    int         i;

    if (rsinfo == NULL || !IsA(rsinfo, ReturnSetInfo) ||
        !(rsinfo->allowedModes & SFRM_Materialize))
        ereport(ERROR,
                (errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
                 errmsg("materialize mode required, but it is not allowed in this context")));

    if (get_call_result_type(fcinfo, NULL, &tupdesc) != TYPEFUNC_COMPOSITE)
        elog(ERROR, "return type must be a row type");

    oldcontext = MemoryContextSwitchTo(rsinfo->econtext->ecxt_per_query_memory);
    tupdesc = CreateTupleDescCopy(tupdesc);
    tupstore = tuplestore_begin_heap(true, false, work_mem);
    rsinfo->returnMode = SFRM_Materialize;
    rsinfo->setResult = tupstore;
    rsinfo->setDesc = tupdesc;
    MemoryContextSwitchTo(oldcontext);

    num_backends = pgstat_fetch_stat_numbackends();
    for (i = 1; i <= num_backends; i++)
    {
        LocalPgBackendStatus *local;
        PgBackendStatus *be;
        Datum       values[PROGRESS_COLS];
        bool        nulls[PROGRESS_COLS];
        char       *datname;
        int64       phase;

#if PG_VERSION_NUM >= 160000
        local = pgstat_get_local_beentry_by_index(i);
#else
        local = pgstat_fetch_stat_local_beentry(i);
#endif
        if (local == NULL)
            continue;
        be = &local->backendStatus;
        if (be->st_progress_command != CHECKSUM_PROGRESS_COMMAND)
            continue;

        memset(nulls, 0, sizeof(nulls));
        values[0] = Int32GetDatum(be->st_procpid);
        values[1] = ObjectIdGetDatum(be->st_databaseid);
        datname = get_database_name(be->st_databaseid);
        if (datname != NULL)
            values[2] = DirectFunctionCall1(namein, CStringGetDatum(datname));
        else
            nulls[2] = true;

        if (!has_privs_of_role(GetUserId(), be->st_userid) &&
            !has_privs_of_role(GetUserId(), ROLE_PG_READ_ALL_STATS))
        {
            int         j;

            for (j = 3; j < PROGRESS_COLS; j++)
                nulls[j] = true;
        }
        else
        {
            phase = be->st_progress_param[PROG_PHASE];
            values[3] = CStringGetTextDatum(phase == PHASE_DATABASE ?
                                            "database" : "relation");
            if (OidIsValid((Oid) be->st_progress_param[PROG_RELID]))
                values[4] = ObjectIdGetDatum((Oid) be->st_progress_param[PROG_RELID]);
            else
                nulls[4] = true;
            values[5] = Int64GetDatum(be->st_progress_param[PROG_BLOCKS_TOTAL]);
            values[6] = Int64GetDatum(be->st_progress_param[PROG_BLOCKS_DONE]);
            if (phase == PHASE_DATABASE)
            {
                values[7] = Int64GetDatum(be->st_progress_param[PROG_RELATIONS_TOTAL]);
                values[8] = Int64GetDatum(be->st_progress_param[PROG_RELATIONS_DONE]);
            }
            else
                nulls[7] = nulls[8] = true;
        }

        tuplestore_putvalues(tupstore, tupdesc, values, nulls);
    }

    return (Datum) 0;
}
