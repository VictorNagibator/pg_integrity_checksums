/*-------------------------------------------------------------------------
 *
 * checksum_progress.h
 *    Progress of long checksum scans, reported through the backend status
 *    (pg_integrity_checksums_progress())
 *
 *-------------------------------------------------------------------------
 */
#ifndef PG_INTEGRITY_CHECKSUMS_PROGRESS_H
#define PG_INTEGRITY_CHECKSUMS_PROGRESS_H

#include "checksum_internal.h"

/* A relation scan: called when a block reader starts and ends. */
extern bool checksum_progress_begin_relation(Relation rel, BlockNumber nblocks);
extern void checksum_progress_blocks_done(uint64 done);
extern void checksum_progress_end_relation(bool started);

/* A database scan. */
extern bool checksum_progress_begin_database(uint32 nrelations);
extern void checksum_progress_relations_finished(uint32 n);
extern void checksum_progress_relations_claimed(uint32 claimed, int workers);
extern void checksum_progress_parallel_relations_done(uint32 n);
extern void checksum_progress_end_database(bool started);

#endif /* PG_INTEGRITY_CHECKSUMS_PROGRESS_H */
