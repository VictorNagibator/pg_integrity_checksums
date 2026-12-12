/*-------------------------------------------------------------------------
 *
 * checksum_database.h
 *    Interfaces shared by the database checksum modules
 *    (checksum_database.c, checksum_database_relation.c,
 *    checksum_database_group.c); not used elsewhere
 *
 *-------------------------------------------------------------------------
 */
#ifndef PG_INTEGRITY_CHECKSUMS_DATABASE_H
#define PG_INTEGRITY_CHECKSUMS_DATABASE_H

#include "checksum_internal.h"

/* checksum_database_relation.c */
extern void handle_skipped_relation(ChecksumRelationItem *item, uint32 *skipped);
extern void add_relation_result(ChecksumRelationItem *item, uint64 rel_checksum,
                                ChecksumAccum64 *acc, ChecksumLogicalAccum *logical_acc,
                                ChecksumLogicalAccum64 *logical_acc64);
extern void compute_database_relation(ChecksumRelationItem *item, bool physical,
                                      ChecksumAlgo algo, ChecksumAccum64 *acc,
                                      ChecksumLogicalAccum *logical_acc,
                                      ChecksumLogicalAccum64 *logical_acc64,
                                      uint32 *skipped);
extern bool is_fatal_scan_error(int sqlerrcode);
extern bool lock_relation_if_exists(Oid relid);
extern const char *skipped_status_reason(uint8 status);

/* checksum_database_group.c */
extern void compute_database_group(ChecksumRelationItem *items, int n, ChecksumAlgo algo,
                                   ChecksumLogicalAccum *logical_acc,
                                   ChecksumLogicalAccum64 *logical_acc64,
                                   uint32 *skipped);
extern void group_database_items(ChecksumRelationItem *items, uint32 nitems);

#endif /* PG_INTEGRITY_CHECKSUMS_DATABASE_H */
