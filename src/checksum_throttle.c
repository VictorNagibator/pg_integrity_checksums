/*-------------------------------------------------------------------------
 *
 * checksum_throttle.c
 *    Limit on how fast checksum scans read (pg_integrity_checksums.max_read_rate)
 *
 * What counts are the blocks that did not come from shared buffers, taken
 * from this process's buffer usage counters.  That includes TOAST values and
 * the blocks a read stream reads ahead, wherever they are read, and leaves
 * out cached blocks, which cost the storage nothing.
 *
 * The time that the blocks should have taken at the limit, less the time that
 * has passed, is a debt.  A scan sleeps when the debt is worth a sleep.
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"

#include "access/xact.h"
#include "executor/instrument.h"
#include "miscadmin.h"
#include "pgstat.h"
#include "portability/instr_time.h"
#include "storage/latch.h"

#include "checksum_throttle.h"

/* Shorter sleeps are saved up: a wakeup costs more than they are worth. */
#define THROTTLE_MIN_SLEEP_US   10000.0

/*
 * Unused time that later reads may use up.  It evens out reads that come in
 * bursts, and is short so that a pause is not followed by a long burst.
 */
#define THROTTLE_MAX_CREDIT_US  100000.0

/* Look at the limit and at interrupts at least this often. */
#define THROTTLE_MAX_SLEEP_US   1000000.0

int         pg_integrity_checksums_max_read_rate = 0;

static pg_atomic_uint32 *throttle_participants = NULL;
static double throttle_debt_us = 0;
static int64 throttle_blocks = 0;       /* counter at the last look */
static instr_time throttle_time;        /* time of the last look */
static TimestampTz throttle_statement = 0;

static int64
throttle_blocks_read(void)
{
    return pgBufferUsage.shared_blks_read + pgBufferUsage.local_blks_read;
}

/*
 * checksum_throttle_share - divide the rate between the participants of a
 * parallel scan
 *
 * The leader passes NULL before the shared memory goes away.
 */
void
checksum_throttle_share(pg_atomic_uint32 *participants)
{
    throttle_participants = participants;
}

/*
 * checksum_throttle_leave - this participant has no work left
 *
 * The others share its part of the rate: in a database scan one of them can
 * be busy with a large table long after the rest have finished.
 */
void
checksum_throttle_leave(void)
{
    if (throttle_participants != NULL)
        pg_atomic_fetch_sub_u32(throttle_participants, 1);
    throttle_participants = NULL;
}

/*
 * checksum_throttle_begin - do not count what was read before this scan
 *
 * The debt is kept between the scans of one statement: a database of many
 * small tables must not go unlimited.  The next statement takes over what was
 * too short to sleep for, less the time since then, as a client may use one
 * statement for each table; it does not pay for a cancelled scan.
 */
void
checksum_throttle_begin(void)
{
    TimestampTz statement = GetCurrentStatementStartTimestamp();
    instr_time  now;

    INSTR_TIME_SET_CURRENT(now);
    if (statement != throttle_statement)
    {
        instr_time  elapsed = now;

        INSTR_TIME_SUBTRACT(elapsed, throttle_time);
        throttle_statement = statement;
        throttle_debt_us = Min(throttle_debt_us, THROTTLE_MIN_SLEEP_US);
        throttle_debt_us -= INSTR_TIME_GET_MILLISEC(elapsed) * 1000.0;
        throttle_debt_us = Max(throttle_debt_us, 0);
    }
    throttle_blocks = throttle_blocks_read();
    throttle_time = now;
}

/* throttle_update - bring the debt up to date */
static void
throttle_update(int64 unbuffered)
{
    int64       blocks = throttle_blocks_read();
    double      bytes = (double) (blocks - throttle_blocks + unbuffered) * BLCKSZ;
    double      rate = (double) pg_integrity_checksums_max_read_rate * 1024.0;
    instr_time  now;
    instr_time  elapsed;

    if (throttle_participants != NULL)
        rate /= Max(pg_atomic_read_u32(throttle_participants), 1);

    INSTR_TIME_SET_CURRENT(now);
    elapsed = now;
    INSTR_TIME_SUBTRACT(elapsed, throttle_time);

    throttle_debt_us += bytes / rate * 1000000.0;
    throttle_debt_us -= INSTR_TIME_GET_MILLISEC(elapsed) * 1000.0;
    throttle_debt_us = Max(throttle_debt_us, -THROTTLE_MAX_CREDIT_US);
    throttle_blocks = blocks;
    throttle_time = now;
}

/*
 * checksum_throttle_wait - sleep as long as the scan is ahead of the limit
 *
 * "unbuffered" is the number of blocks read past the buffer manager since the
 * last call.  The caller holds no buffer lock.
 */
void
checksum_throttle_wait(uint32 unbuffered)
{
    if (pg_integrity_checksums_max_read_rate <= 0)
        return;

    throttle_update(unbuffered);

    while (throttle_debt_us >= THROTTLE_MIN_SLEEP_US)
    {
        double      sleep_us = Min(throttle_debt_us, THROTTLE_MAX_SLEEP_US);

        (void) WaitLatch(MyLatch,
                         WL_LATCH_SET | WL_TIMEOUT | WL_EXIT_ON_PM_DEATH,
                         (long) (sleep_us / 1000.0),
                         PG_WAIT_EXTENSION);
        ResetLatch(MyLatch);
        CHECK_FOR_INTERRUPTS();

        throttle_update(0);
    }
}
