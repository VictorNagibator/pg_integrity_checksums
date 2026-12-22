/*-------------------------------------------------------------------------
 *
 * checksum_scan.h
 *    Block sources, block readers and heap/index block scans
 *
 *-------------------------------------------------------------------------
 */
#ifndef PG_INTEGRITY_CHECKSUMS_SCAN_H
#define PG_INTEGRITY_CHECKSUMS_SCAN_H

#include "checksum_internal.h"
#include "checksum_parallel.h"

/*
 * ChecksumBlockSource - the blocks one scan reads, in ascending order
 *
 * Either one fixed range [next, end), or the chunks this participant claims
 * from the shared counter of a parallel scan (pstate != NULL).  A scan reads
 * all of its blocks through one ChecksumBlockReader, so on PostgreSQL 17 and
 * later the read stream keeps reading ahead across chunk boundaries.
 */
typedef struct ChecksumBlockSource
{
    BlockNumber next;           /* next block of the current range */
    BlockNumber end;            /* end (exclusive) of the current range */
    ChecksumParallelState *pstate;  /* claim more ranges here, or NULL */
} ChecksumBlockSource;

/* Blocks of the TOAST relation of a table, 0 when it has none. */
extern BlockNumber pg_integrity_checksums_toast_blocks(Relation rel);

extern void checksum_block_source_range(ChecksumBlockSource *src,
                                        BlockNumber start, BlockNumber end);
extern void checksum_block_source_shared(ChecksumBlockSource *src,
                                         ChecksumParallelState *pstate);

/*
 * ChecksumBlockReader - reads the blocks of a ChecksumBlockSource
 *
 * checksum_block_reader_next() returns the next block pinned (not locked),
 * or InvalidBuffer when the source is exhausted.  On PostgreSQL 17 and later
 * the blocks come from a read stream, which issues the reads ahead of time
 * (and asynchronously from PostgreSQL 18); on older versions, and when a
 * parallel scan claims only a few blocks at a time, each block is read with
 * ReadBufferExtended() when it is needed.
 */
typedef struct ChecksumBlockReader
{
    Relation    rel;
    ChecksumBlockSource *src;
    BufferAccessStrategy bstrategy;
    struct ReadStream *stream;  /* NULL before PostgreSQL 17 and for small
                                 * claims of a parallel scan */
    uint64      nread;          /* blocks returned so far */
    bool        progress_started;   /* this reader started the progress
                                     * command */
} ChecksumBlockReader;

extern void checksum_block_reader_begin(ChecksumBlockReader *reader,
                                        Relation rel,
                                        ChecksumBlockSource *src,
                                        BufferAccessStrategy bstrategy);
extern Buffer checksum_block_reader_next(ChecksumBlockReader *reader);
extern void checksum_block_reader_end(ChecksumBlockReader *reader);

/*
 * TupleVisitor - called for every heap tuple that is visible to a snapshot
 *
 * When scan_visible_tuples() is called with needs_lock, the page is
 * share-locked for the duration of the call; use that only for visitors that
 * read tuple header fields which concurrent backends may change (xmax,
 * infomask) and that do nothing but local computation.  Otherwise the buffer
 * is only pinned: the pin keeps the tuple in place (pruning needs a cleanup
 * lock), and the visitor may detoast, call type I/O functions or evaluate
 * expressions, none of which may run while a buffer content lock is held.
 */
typedef void (*TupleVisitor) (Relation rel, Page page, BlockNumber blkno,
                              OffsetNumber offnum, HeapTuple tuple,
                              void *arg);

/*
 * Block scans.  Each reads the blocks of "src": one range for a serial scan,
 * or the chunks claimed by this participant of a parallel scan.
 */
extern void scan_visible_tuples(Relation rel, ChecksumBlockSource *src,
                                Snapshot snapshot,
                                BufferAccessStrategy bstrategy,
                                bool needs_lock,
                                TupleVisitor visitor, void *arg);

/*
 * The block-range scans hash with "algo" and fold every item into "agg",
 * whose kind the caller chose (see checksum_agg_init_physical() and
 * checksum_agg_init_logical()).
 */
extern void scan_table_blocks_physical(Relation rel,
                                       ChecksumBlockSource *src,
                                       bool include_header,
                                       Snapshot snapshot, ChecksumAlgo algo,
                                       ChecksumAggregate *agg,
                                       BufferAccessStrategy bstrategy);
extern void scan_table_blocks_logical(Relation rel,
                                      ChecksumBlockSource *src,
                                      Snapshot snapshot,
                                      ChecksumAlgo algo,
                                      ChecksumAggregate *agg,
                                      BufferAccessStrategy bstrategy,
                                      TupleDesc order_desc);
extern void scan_index_blocks_physical(Relation idxRel,
                                       ChecksumBlockSource *src,
                                       bool is_brin,
                                       ChecksumAlgo algo,
                                       ChecksumAggregate *agg,
                                       BufferAccessStrategy bstrategy);

#endif /* PG_INTEGRITY_CHECKSUMS_SCAN_H */
