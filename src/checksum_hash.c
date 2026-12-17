/*-------------------------------------------------------------------------
 *
 * checksum_hash.c
 *    SQL hash entry points and order-independent aggregation
 *
 * The FNV-1a, CRC-32C and hash combination primitives, and the per-item
 * accumulator steps, are static inline functions in checksum_hash.h.
 * XXH3 comes from the vendored xxHash library (third_party/xxhash).
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"
#include "fmgr.h"
#include "access/htup_details.h"
#include "utils/builtins.h"

#include "checksum_internal.h"
#include "checksum_hash.h"

/*
 * Compile xxHash into this translation unit only: XXH_INLINE_ALL makes all of
 * its functions static.  Streaming and the 32-bit/XXH64 variants are unused.
 * The library predates some of PostgreSQL's warning flags.  Inlining it into
 * every caller (through checksum_hash.h) made no measurable difference.
 */
#define XXH_INLINE_ALL
#define XXH_NO_STREAM
#if defined(__GNUC__)
#pragma GCC diagnostic push
#pragma GCC diagnostic ignored "-Wdeclaration-after-statement"
#endif
#include "xxhash/xxhash.h"
#if defined(__GNUC__)
#pragma GCC diagnostic pop
#endif

/*
 * xxh3_64_hash - XXH3 64-bit hash of a byte range with a seed
 *
 * XXH3 reads its input as little-endian, so the result is the same on every
 * platform.  Seed 0 is XXH3's default.
 */
uint64
xxh3_64_hash(const void *data, size_t len, uint64 seed)
{
    return (uint64) XXH3_64bits_withSeed(data, len, (XXH64_hash_t) seed);
}

/*-------------------------------------------------------------------------
 * SQL argument handling and hash entry points
 *-------------------------------------------------------------------------
 */

/*
 * checksum_algorithm - parse the SQL algorithm name
 *
 * The generic SQL functions accept the algorithm as text so future built-in
 * algorithms can be added without creating another family of function names.
 */
ChecksumAlgo
checksum_algorithm(text *value)
{
    char       *name = text_to_cstring(value);
    ChecksumAlgo result;

    if (strcmp(name, "fnv32") == 0)
        result = CHECKSUM_ALGO_FNV32;
    else if (strcmp(name, "fnv64") == 0)
        result = CHECKSUM_ALGO_FNV64;
    else if (strcmp(name, "crc32c") == 0)
        result = CHECKSUM_ALGO_CRC32C;
    else if (strcmp(name, "xxh3") == 0)
        result = CHECKSUM_ALGO_XXH3;
    else
        ereport(ERROR,
                (errcode(ERRCODE_INVALID_PARAMETER_VALUE),
                 errmsg("unknown checksum algorithm \"%s\"", name),
                 errhint("Supported algorithms are fnv32, fnv64, crc32c and xxh3.")));

    pfree(name);
    return result;
}

/*
 * checksum_bytea - return a digest as big-endian bytes
 *
 * Big-endian keeps the SQL representation independent of the server's
 * native byte order and makes the value easy to render as hex.
 */
bytea *
checksum_bytea(uint64 value, int len)
{
    bytea      *result = palloc(VARHDRSZ + len);
    unsigned char *bytes;
    int         i;

    SET_VARSIZE(result, VARHDRSZ + len);
    bytes = (unsigned char *) VARDATA(result);

    for (i = 0; i < len; i++)
        bytes[len - 1 - i] = (unsigned char) ((value >> (i * 8)) & 0xFF);

    return result;
}

/*
 * pg_data_checksum_algo - generic binary data checksum
 */
PG_FUNCTION_INFO_V1(pg_data_checksum_algo);

Datum
pg_data_checksum_algo(PG_FUNCTION_ARGS)
{
    bytea      *data;
    int64       seed;
    ChecksumAlgo algorithm;

    data = PG_GETARG_BYTEA_PP(0);
    seed = PG_GETARG_INT64(1);
    algorithm = checksum_algorithm(PG_GETARG_TEXT_PP(2));

    PG_RETURN_BYTEA_P(checksum_bytea(hash_bytes_algo((uint64) seed,
                                                     VARDATA_ANY(data),
                                                     VARSIZE_ANY_EXHDR(data),
                                                     algorithm),
                                     checksum_algo_len(algorithm)));
}

/*
 * pg_text_checksum_algo - generic text checksum
 */
PG_FUNCTION_INFO_V1(pg_text_checksum_algo);

Datum
pg_text_checksum_algo(PG_FUNCTION_ARGS)
{
    text       *input_text;
    int64       seed;
    ChecksumAlgo algorithm;

    input_text = PG_GETARG_TEXT_PP(0);
    seed = PG_GETARG_INT64(1);
    algorithm = checksum_algorithm(PG_GETARG_TEXT_PP(2));

    PG_RETURN_BYTEA_P(checksum_bytea(hash_bytes_algo((uint64) seed,
                                                     VARDATA_ANY(input_text),
                                                     VARSIZE_ANY_EXHDR(input_text),
                                                     algorithm),
                                     checksum_algo_len(algorithm)));
}

/*
 * pg_checksum_bigint - convert a 4- or 8-byte digest to a signed bigint
 *
 * Four-byte values are sign-extended so the generic fnv32 result matches the
 * historical int32 SQL functions. Eight-byte values use the two's-complement
 * representation of uint64.
 */
PG_FUNCTION_INFO_V1(pg_checksum_bigint);

Datum
pg_checksum_bigint(PG_FUNCTION_ARGS)
{
    bytea      *value;
    unsigned char *bytes;
    int         len;
    uint64      result = 0;
    int         i;
    bool        unsigned_value = false;

    if (PG_NARGS() > 1)
        unsigned_value = PG_GETARG_BOOL(1);

    value = PG_GETARG_BYTEA_PP(0);
    len = VARSIZE_ANY_EXHDR(value);
    bytes = (unsigned char *) VARDATA_ANY(value);

    if (len != 4 && len != 8)
        ereport(ERROR,
                (errcode(ERRCODE_INVALID_PARAMETER_VALUE),
                 errmsg("checksum digest must be 4 or 8 bytes, got %d", len)));

    for (i = 0; i < len; i++)
        result = (result << 8) | bytes[i];

    if (len == 4)
    {
        if (unsigned_value)
            PG_RETURN_INT64((int64) (uint32) result);
        PG_RETURN_INT64((int64) (int32) (uint32) result);
    }

    PG_RETURN_INT64((int64) result);
}

/*-------------------------------------------------------------------------
 * Order-independent aggregation
 *-------------------------------------------------------------------------
 */

/*
 * checksum_agg_finalize - convert an aggregate into the final checksum
 *
 * A 32-bit kind returns a zero-extended 32-bit value.  Every kind maps an
 * empty aggregate to the FNV offset basis of its width.  The finalization
 * rules are part of stored baselines and must never change:
 *
 * XOR32: the XOR itself; a non-empty aggregate never yields the empty
 *        sentinel or zero (both become 0x7FFFFFFF).
 * XOR64: the XOR combined with the count, so adding or removing items
 *        changes the result even in degenerate cases.
 * SUM32, SUM64: the mixed sum XORed with the mixed count (folded to 32 bits
 *        for SUM32); zero and the NULL marker are remapped.
 */
uint64
checksum_agg_finalize(const ChecksumAggregate *agg)
{
    uint64      mixed;
    uint32      result;

    switch (agg->kind)
    {
        case CHECKSUM_AGG_XOR32:
            if (agg->count == 0)
                return FNV_BASIS_32;
            result = (uint32) agg->state;
            if (result == 0 || result == FNV_BASIS_32)
                return 0x7FFFFFFF;
            return result;

        case CHECKSUM_AGG_XOR64:
            if (agg->count == 0)
                return FNV_BASIS_64;
            return combine_checksums_64(agg->state, agg->count);

        case CHECKSUM_AGG_SUM32:
            if (agg->count == 0)
                return FNV_BASIS_32;
            mixed = hash_mix64(agg->state) ^ hash_mix64(agg->count);
            result = hash_mix32((uint32) mixed ^ (uint32) (mixed >> 32));
            if (result == 0 || result == CHECKSUM_NULL)
                result = hash_mix32(result ^ FNV_BASIS_32);
            return result;

        case CHECKSUM_AGG_SUM64:
            if (agg->count == 0)
                return FNV_BASIS_64;
            mixed = hash_mix64(agg->state) ^ hash_mix64(agg->count);
            if (mixed == 0 || mixed == CHECKSUM_NULL_64)
                mixed = hash_mix64(mixed ^ FNV_BASIS_64);
            return mixed;
    }

    pg_unreachable();
}
