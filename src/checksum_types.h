/*-------------------------------------------------------------------------
 *
 * checksum_types.h
 *    Canonical logical encoding of values
 *
 *-------------------------------------------------------------------------
 */
#ifndef PG_INTEGRITY_CHECKSUMS_TYPES_H
#define PG_INTEGRITY_CHECKSUMS_TYPES_H

#include "checksum_internal.h"

/* Opaque per-type cache entry; see checksum_types.c. */
typedef struct LogicalTypeInfo LogicalTypeInfo;

/*
 * LogicalColumnHint - per-column accelerator for logical value hashing
 *
 * Remembers the type cache entry of the last value hashed with it and the
 * hash prefix (type tag and position) of that value; see
 * pg_cell_checksum_canonical_hinted().  Zero-initialize before first use.
 */
typedef struct LogicalColumnHint
{
    LogicalTypeInfo *info;
    uint64      generation;     /* type cache generation of info */
    uint64      prefix;         /* tag prefix combined with attnum */
    int         attnum;
    ChecksumAlgo algo;
} LogicalColumnHint;

/* Canonical logical encoding. */
extern void logical_type_cache_invalidate(Datum arg, int cacheid,
                                          uint32 hashvalue);
extern uint64 pg_cell_checksum_canonical_algo(Datum value, bool isnull,
                                              Oid typid, int32 typmod,
                                              int attnum, ChecksumAlgo algo);

extern uint64 pg_cell_checksum_canonical_hinted(Datum value, bool isnull,
                                                Oid typid, int32 typmod,
                                                int attnum, ChecksumAlgo algo,
                                                LogicalColumnHint *hint);

#endif /* PG_INTEGRITY_CHECKSUMS_TYPES_H */
