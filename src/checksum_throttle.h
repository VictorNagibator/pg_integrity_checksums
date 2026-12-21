/*-------------------------------------------------------------------------
 *
 * checksum_throttle.h
 *    Limit on how fast checksum scans read (pg_integrity_checksums.max_read_rate)
 *
 *-------------------------------------------------------------------------
 */
#ifndef PG_INTEGRITY_CHECKSUMS_THROTTLE_H
#define PG_INTEGRITY_CHECKSUMS_THROTTLE_H

#include "checksum_internal.h"
#include "port/atomics.h"

/* GUC, in kB per second; 0 means no limit. */
extern int  pg_integrity_checksums_max_read_rate;

/* Called when a scan starts, and between its blocks and rows. */
extern void checksum_throttle_begin(void);
extern void checksum_throttle_wait(uint32 unbuffered);

/* The shared number of processes that divide the rate, NULL for this one. */
extern void checksum_throttle_share(pg_atomic_uint32 *participants);
extern void checksum_throttle_leave(void);

#endif /* PG_INTEGRITY_CHECKSUMS_THROTTLE_H */
