/*-------------------------------------------------------------------------
 *
 * checksum_hash.h
 *    Byte hashing primitives, hash combination and order-independent aggregation
 *
 *-------------------------------------------------------------------------
 */
#ifndef PG_INTEGRITY_CHECKSUMS_HASH_H
#define PG_INTEGRITY_CHECKSUMS_HASH_H

#include "checksum_internal.h"

/*-------------------------------------------------------------------------
 * Byte hashing (FNV-1a, CRC-32C, XXH3) and hash combination
 *
 * These primitives run several times per column of every row, so they are
 * defined here as static inline functions: calls across translation units
 * cannot be inlined by the compiler, and the call overhead is a large part
 * of a logical table checksum.  Their results are part of stored baselines
 * and must never change.
 *-------------------------------------------------------------------------
 */

/*
 * fnv1a_32_buf - continue an FNV-1a hash over a byte range
 *
 * Unlike fnv1a_32_hash(), the incoming hash is used as-is (an all-zero value
 * is a legitimate state), so calls may be chained over several buffers and
 * still produce exactly what a single pass over their concatenation would.
 */
static inline uint32
fnv1a_32_buf(const unsigned char *bytes, size_t len, uint32 hash)
{
    for (size_t i = 0; i < len; i++)
    {
        hash ^= bytes[i];
        hash *= FNV_PRIME_32;
    }

    return hash;
}

/*
 * fnv1a_32_hash - FNV-1a 32-bit hash
 *
 * Standard FNV-1a: each input byte is XORed into the hash, which is then
 * multiplied by the FNV prime.  This is unrelated to PostgreSQL's own 16-bit
 * page checksum algorithm.  A zero seed is treated as "no seed" and selects
 * FNV_BASIS_32, so seed 0 and seed FNV_BASIS_32 give identical results.
 */
static inline uint32
fnv1a_32_hash(const void *data, size_t len, uint32 seed)
{
    return fnv1a_32_buf((const unsigned char *) data, len,
                        seed == 0 ? FNV_BASIS_32 : seed);
}

/* fnv1a_64_buf - continue an FNV-1a 64-bit hash over a byte range */
static inline uint64
fnv1a_64_buf(const unsigned char *bytes, size_t len, uint64 hash)
{
    for (size_t i = 0; i < len; i++)
    {
        hash ^= bytes[i];
        hash *= FNV_PRIME_64;
    }

    return hash;
}

/*
 * fnv1a_64_hash - FNV-1a 64-bit hash
 *
 * A zero seed selects the standard offset basis, matching the convention of
 * the 32-bit helper.
 */
static inline uint64
fnv1a_64_hash(const void *data, size_t len, uint64 seed)
{
    return fnv1a_64_buf((const unsigned char *) data, len,
                        seed == 0 ? FNV_BASIS_64 : seed);
}

/*
 * crc32c_update - continue a CRC-32C (Castagnoli) over a byte range
 *
 * "crc" is a finished CRC-32C value: 0 starts a new one, and passing the
 * result of a previous call continues it, so chained calls give the CRC of
 * the concatenation (the convention of zlib's crc32() and Go's
 * crc32.Update()).  PostgreSQL's hardware-accelerated implementation keeps
 * its intermediate state byte-swapped on big-endian machines (only the
 * slicing-by-8 fallback runs there); FIN_CRC32C() undoes that, and so must
 * the conversion back to a state.
 */
static inline uint32
crc32c_update(uint32 crc, const void *data, size_t len)
{
    pg_crc32c   state;

#ifdef WORDS_BIGENDIAN
    state = pg_bswap32(crc ^ 0xFFFFFFFF);
#else
    state = crc ^ 0xFFFFFFFF;
#endif
    COMP_CRC32C(state, data, len);
    FIN_CRC32C(state);

    return state;
}

/* xxh3_64_hash - XXH3 64-bit with a seed; see checksum_hash.c */
extern uint64 xxh3_64_hash(const void *data, size_t len, uint64 seed);

/*
 * hash_bytes_algo - hash a byte range with the selected algorithm
 *
 * "seed" is the running hash, or 0 to start a new one: the FNV offset basis,
 * the standard CRC-32C initial value, XXH3's default seed.  32-bit results
 * are zero-extended.
 */
static inline uint64
hash_bytes_algo(uint64 seed, const void *data, size_t len, ChecksumAlgo algo)
{
    switch (algo)
    {
        case CHECKSUM_ALGO_FNV32:
            return fnv1a_32_hash(data, len, (uint32) seed);
        case CHECKSUM_ALGO_CRC32C:
            return crc32c_update((uint32) seed, data, len);
        case CHECKSUM_ALGO_XXH3:
            return xxh3_64_hash(data, len, seed);
        case CHECKSUM_ALGO_FNV64:
            break;
    }

    return fnv1a_64_hash(data, len, seed);
}

/*
 * combine_checksums - combine two 32-bit hash values using FNV-1a
 *
 * Feeds the four bytes of new_val into the running hash, most significant
 * byte first.  The result depends on the order of the arguments.  Note that
 * combine_checksums_64() feeds its bytes least significant first; both byte
 * orders are part of the stored baseline values and must not change.
 */
static inline uint32
combine_checksums(uint32 current, uint32 new_val)
{
    uint32      hash = current;

    hash ^= (new_val >> 24) & 0xFF;
    hash *= FNV_PRIME_32;
    hash ^= (new_val >> 16) & 0xFF;
    hash *= FNV_PRIME_32;
    hash ^= (new_val >> 8) & 0xFF;
    hash *= FNV_PRIME_32;
    hash ^= new_val & 0xFF;
    hash *= FNV_PRIME_32;

    return hash;
}

/*
 * combine_checksums_64 - combine two 64-bit hash values using FNV-1a
 *
 * The bytes of new_val are fed least significant first.
 */
static inline uint64
combine_checksums_64(uint64 current, uint64 new_val)
{
    uint64      hash = current;

    for (int i = 0; i < 8; i++)
    {
        hash ^= (new_val >> (i * 8)) & 0xFF;
        hash *= FNV_PRIME_64;
    }

    return hash;
}

/*
 * combine_hash - order-dependent combination with the selected algorithm
 *
 * For 32-bit algorithms both operands are truncated to 32 bits.  The FNV
 * algorithms keep their historical byte orders (see combine_checksums()); the
 * others hash new_val as little-endian bytes, 4 or 8 of them, continuing
 * from "current".
 */
static inline uint64
combine_hash(uint64 current, uint64 new_val, ChecksumAlgo algo)
{
    unsigned char bytes[8];

    switch (algo)
    {
        case CHECKSUM_ALGO_FNV32:
            return combine_checksums((uint32) current, (uint32) new_val);
        case CHECKSUM_ALGO_FNV64:
            return combine_checksums_64(current, new_val);
        case CHECKSUM_ALGO_CRC32C:
        case CHECKSUM_ALGO_XXH3:
            break;
    }

    for (int i = 0; i < 8; i++)
        bytes[i] = (unsigned char) (new_val >> (i * 8));

    if (algo == CHECKSUM_ALGO_CRC32C)
        return crc32c_update((uint32) current, bytes, 4);

    return xxh3_64_hash(bytes, 8, current);
}

/*
 * hash_mix32 - 32-bit avalanche finalizer (MurmurHash3 fmix32)
 *
 * Spreads the bits of a hash before it is folded into an order-independent
 * aggregate, so that correlated inputs contribute uniformly.
 */
static inline uint32
hash_mix32(uint32 h)
{
    h ^= h >> 16;
    h *= 0x85EBCA6Bu;
    h ^= h >> 13;
    h *= 0xC2B2AE35u;
    h ^= h >> 16;
    return h;
}

/* hash_mix64 - 64-bit avalanche finalizer (MurmurHash3 fmix64) */
static inline uint64
hash_mix64(uint64 h)
{
    h ^= h >> 33;
    h *= UINT64CONST(0xFF51AFD7ED558CCD);
    h ^= h >> 33;
    h *= UINT64CONST(0xC4CEB9FE1A85EC53);
    h ^= h >> 33;
    return h;
}

/* SQL argument validation/encoding shared by the hash entry points. */
extern ChecksumAlgo checksum_algorithm(text *value);
extern bytea *checksum_bytea(uint64 value, int len);

/*
 * Order-independent aggregation.  The per-item "add" steps run once per row
 * or page and are inline for the same reason as the hash primitives.
 */

/* checksum_agg_init - start an empty aggregate of the given kind */
static inline void
checksum_agg_init(ChecksumAggregate *agg, ChecksumAggKind kind)
{
    agg->kind = kind;
    agg->state = 0;
    agg->count = 0;
}

/* checksum_agg_init_physical - an aggregate for physical hashes of "algo" */
static inline void
checksum_agg_init_physical(ChecksumAggregate *agg, ChecksumAlgo algo)
{
    checksum_agg_init(agg, checksum_algo_is32(algo) ?
                      CHECKSUM_AGG_XOR32 : CHECKSUM_AGG_XOR64);
}

/* checksum_agg_init_logical - an aggregate for logical hashes of "algo" */
static inline void
checksum_agg_init_logical(ChecksumAggregate *agg, ChecksumAlgo algo)
{
    checksum_agg_init(agg, checksum_algo_is32(algo) ?
                      CHECKSUM_AGG_SUM32 : CHECKSUM_AGG_SUM64);
}

/*
 * checksum_agg_add - fold one raw item hash into an aggregate
 *
 * 32-bit kinds use only the low 32 bits of "h".
 */
static inline void
checksum_agg_add(ChecksumAggregate *agg, uint64 h)
{
    switch (agg->kind)
    {
        case CHECKSUM_AGG_XOR32:
            agg->state ^= hash_mix32((uint32) h);
            break;
        case CHECKSUM_AGG_XOR64:
            agg->state ^= hash_mix64(h);
            break;
        case CHECKSUM_AGG_SUM32:
            agg->state += hash_mix64((uint64) (uint32) h);
            break;
        case CHECKSUM_AGG_SUM64:
            agg->state += hash_mix64(h);
            break;
    }
    agg->count++;
}

/*
 * checksum_agg_merge - fold in another participant's (state, count)
 *
 * "state" is already a combination of mixed hashes, so it is not re-mixed.
 * Used to merge the fixed-size results of parallel workers and of separately
 * aggregated parts.
 */
static inline void
checksum_agg_merge(ChecksumAggregate *agg, uint64 state, uint64 count)
{
    if (agg->kind == CHECKSUM_AGG_XOR32 || agg->kind == CHECKSUM_AGG_XOR64)
        agg->state ^= state;
    else
        agg->state += state;
    agg->count += count;
}

extern uint64 checksum_agg_finalize(const ChecksumAggregate *agg);

#endif /* PG_INTEGRITY_CHECKSUMS_HASH_H */
