/*-------------------------------------------------------------------------
 *
 * checksum_validation.c
 *    Relation, page and tuple validation used by all checksum levels
 *
 *-------------------------------------------------------------------------
 */
#include "postgres.h"
#include "access/brin_page.h"
#include "access/ginblock.h"
#include "access/gist.h"
#include "access/hash.h"
#include "access/heapam.h"
#include "access/htup_details.h"
#include "access/nbtree.h"
#include "access/spgist_private.h"
#include "access/tupmacs.h"
#include "catalog/pg_am.h"
#include "access/tableam.h"
#include "catalog/index.h"
#include "catalog/pg_class.h"
#include "miscadmin.h"
#include "storage/bufmgr.h"
#include "storage/bufpage.h"
#include "utils/acl.h"
#include "utils/lsyscache.h"
#include "utils/rel.h"
#include "utils/rls.h"
#include "utils/syscache.h"

#include "checksum_internal.h"
#include "checksum_hash.h"
#include "checksum_validation.h"
#include "checksum_scan.h"

/*-------------------------------------------------------------------------
 * Relation, page and tuple validation helpers
 *-------------------------------------------------------------------------
 */

/*
 * pg_integrity_checksums_require_select - enforce SELECT privilege and RLS
 *
 * The checksum functions read relation storage directly, without going
 * through the executor.  They must therefore perform the same privilege
 * check the executor would perform, and they cannot apply row-level
 * security policies: a relation protected by RLS must be rejected rather
 * than scanned behind the policy's back.
 *
 * Indexes carry no ACL of their own, so the privilege check for an index
 * is performed on the underlying heap relation.
 */
void
pg_integrity_checksums_require_select(Oid reloid)
{
    Oid         acl_relid = reloid;
    char        relkind = get_rel_relkind(reloid);
    AclResult   aclresult;
    ObjectType  objtype = OBJECT_TABLE;
    char       *relname;

    if (relkind == RELKIND_INDEX || relkind == RELKIND_PARTITIONED_INDEX)
        acl_relid = IndexGetRelation(reloid, false);

    aclresult = pg_class_aclcheck(acl_relid, GetUserId(), ACL_SELECT);
    if (aclresult != ACLCHECK_OK)
    {
        relname = get_rel_name(acl_relid);
        if (relname == NULL)
            ereport(ERROR,
                    (errcode(ERRCODE_UNDEFINED_TABLE),
                     errmsg("relation with OID %u does not exist", acl_relid)));

        if (get_rel_relkind(acl_relid) == RELKIND_SEQUENCE)
            objtype = OBJECT_SEQUENCE;
        aclcheck_error(aclresult, objtype, relname);
    }

    /*
     * check_enable_rls() accounts for superusers, roles with BYPASSRLS and
     * table owners (including FORCE ROW LEVEL SECURITY).
     */
    if (check_enable_rls(acl_relid, GetUserId(), true) == RLS_ENABLED)
    {
        relname = get_rel_name(acl_relid);
        ereport(ERROR,
                (errcode(ERRCODE_INSUFFICIENT_PRIVILEGE),
                 errmsg("cannot compute checksum of relation \"%s\" because row-level security is enabled",
                        relname ? relname : "?"),
                 errhint("Use a role with BYPASSRLS, the table owner, or disable RLS for this operation.")));
    }
}

/*
 * pg_integrity_checksums_require_own_temp - reject temporary relations of other sessions
 *
 * Their pages live in the other backend's local buffers, so the file is not
 * a meaningful copy to read.  Not every read path of the server checks this:
 * a scan through a read stream (PostgreSQL 17+) read the stale file, often
 * empty, without an error.
 */
void
pg_integrity_checksums_require_own_temp(Relation rel)
{
    if (RELATION_IS_OTHER_TEMP(rel))
        ereport(ERROR,
                (errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
                 errmsg("cannot access temporary tables of other sessions")));
}

/*
 * pg_integrity_checksums_check_relation_kind - reject unsupported relation kinds
 *
 * Ordinary tables and materialized views always pass.  Partitioned tables
 * and TOAST relations pass only when the caller says it can handle them;
 * indexes, sequences and every other kind raise an error.  So does a
 * temporary relation of another session.
 */
void
pg_integrity_checksums_check_relation_kind(Relation rel, bool allow_toast,
                                 bool allow_partitioned)
{
    char        relkind = rel->rd_rel->relkind;

    pg_integrity_checksums_require_own_temp(rel);

    if (relkind == RELKIND_RELATION || relkind == RELKIND_MATVIEW)
    {
        /*
         * The page and tuple code understands only the heap format; a table
         * stored by another table access method would be misparsed.
         */
        if (rel->rd_rel->relam != HEAP_TABLE_AM_OID)
            ereport(ERROR,
                    (errcode(ERRCODE_FEATURE_NOT_SUPPORTED),
                     errmsg("relation \"%s\" does not use the heap table access method",
                            RelationGetRelationName(rel)),
                     errdetail("Only heap tables are supported.")));
        return;
    }

    if (relkind == RELKIND_PARTITIONED_TABLE)
    {
        if (allow_partitioned)
            return;

        ereport(ERROR,
                (errcode(ERRCODE_WRONG_OBJECT_TYPE),
                 errmsg("partitioned table \"%s\" has no storage of its own",
                        RelationGetRelationName(rel))));
    }

    if (relkind == RELKIND_TOASTVALUE)
    {
        if (allow_toast)
            return;

        ereport(ERROR,
                (errcode(ERRCODE_WRONG_OBJECT_TYPE),
                 errmsg("TOAST relation \"%s\" is not a heap relation",
                        RelationGetRelationName(rel))));
    }

    switch (relkind)
    {
        case RELKIND_INDEX:
        case RELKIND_PARTITIONED_INDEX:
            ereport(ERROR,
                    (errcode(ERRCODE_WRONG_OBJECT_TYPE),
                     errmsg("relation \"%s\" is an index, not a table",
                            RelationGetRelationName(rel))));
            break;
        case RELKIND_SEQUENCE:
            ereport(ERROR,
                    (errcode(ERRCODE_WRONG_OBJECT_TYPE),
                     errmsg("relation \"%s\" is a sequence, not a table",
                            RelationGetRelationName(rel))));
            break;
        default:
            ereport(ERROR,
                    (errcode(ERRCODE_WRONG_OBJECT_TYPE),
                     errmsg("relation \"%s\" is not a table with storage",
                            RelationGetRelationName(rel))));
            break;
    }
}

/*
 * pg_integrity_checksums_relation_has_storage - can pg_page_checksum() read pages?
 */
bool
pg_integrity_checksums_relation_has_storage(Relation rel)
{
    switch (rel->rd_rel->relkind)
    {
        case RELKIND_RELATION:
        case RELKIND_MATVIEW:
        case RELKIND_INDEX:
        case RELKIND_SEQUENCE:
        case RELKIND_TOASTVALUE:
            return true;
        default:
            return false;
    }
}

/*
 * pg_integrity_checksums_page_header_sane - cheap structural validation of a page
 *
 * This mirrors the header checks of PageIsVerified(), without the checksum
 * part.  It is used before following line pointers, so that a corrupted
 * page produces a clean error instead of crashing the backend that is
 * supposed to detect the corruption.
 */
bool
pg_integrity_checksums_page_header_sane(Page page)
{
    PageHeader  phdr = (PageHeader) page;

    return (phdr->pd_flags & ~PD_VALID_FLAG_BITS) == 0 &&
        phdr->pd_lower >= SizeOfPageHeaderData &&
        phdr->pd_lower <= phdr->pd_upper &&
        phdr->pd_upper <= phdr->pd_special &&
        phdr->pd_special <= BLCKSZ &&
        phdr->pd_special == MAXALIGN(phdr->pd_special);
}

/*
 * pg_integrity_checksums_page_is_zero - is the whole block zero?
 *
 * PageIsNew() only tests pd_upper == 0.  A page read through shared buffers
 * that has pd_upper == 0 is all zeroes (PageIsVerified() rejects it
 * otherwise), but a page read directly from disk may be a corrupt page whose
 * header happens to have pd_upper == 0.  Such a page must not be reported
 * as new, as PageIsVerified() and pg_basebackup do.
 */
bool
pg_integrity_checksums_page_is_zero(const char *page)
{
    const size_t *words = (const size_t *) page;
    Size        i;

    for (i = 0; i < BLCKSZ / sizeof(size_t); i++)
    {
        if (words[i] != 0)
            return false;
    }
    return true;
}

/*
 * pg_integrity_checksums_check_page - raise a clean error for an insane page header
 */
void
pg_integrity_checksums_check_page(Relation rel, BlockNumber blkno, Page page)
{
    if (PageIsNew(page))
        return;

    if (!pg_integrity_checksums_page_header_sane(page))
        ereport(ERROR,
                (errcode(ERRCODE_DATA_CORRUPTED),
                 errmsg("corrupt page header in relation \"%s\" at block %u",
                        RelationGetRelationName(rel), blkno)));
}

/*
 * pg_integrity_checksums_item_is_sane - validate an item pointer against the page
 *
 * Besides ItemIdIsNormal(), check that the heap tuple is aligned, lies between
 * pd_upper and pd_special and that its length does not run past the end of
 * that area.
 */
bool
pg_integrity_checksums_item_is_sane(Page page, ItemId lp)
{
    PageHeader  phdr = (PageHeader) page;
    Size        offset;
    Size        len;

    if (!ItemIdIsNormal(lp))
        return false;

    /* PageGetItem() asserts that there is storage, which is to be checked. */
    offset = ItemIdGetOffset(lp);
    len = ItemIdGetLength(lp);

    return len > 0 && offset == MAXALIGN(offset) &&
        offset >= phdr->pd_upper &&
        offset + len <= phdr->pd_special;
}

/*
 * pg_integrity_checksums_check_heap_tuple - validate the parts of a heap tuple header
 * that the checksum routines are about to follow.
 */
void
pg_integrity_checksums_check_heap_tuple(Relation rel, BlockNumber blkno,
                              OffsetNumber offnum, HeapTupleHeader tuple,
                              Size len)
{
    if (len < SizeofHeapTupleHeader ||
        tuple->t_hoff < SizeofHeapTupleHeader ||
        tuple->t_hoff > len)
        ereport(ERROR,
                (errcode(ERRCODE_DATA_CORRUPTED),
                 errmsg("corrupt tuple header in relation \"%s\" at block %u, offset %u",
                        RelationGetRelationName(rel), blkno, offnum)));
}

/*
 * tuple_values_fit - do the null bitmap and the stored values of a heap tuple
 * lie within it?
 *
 * Walks the attributes as heap_deform_tuple() does, which trusts the tuple: a
 * corrupt length sends it, and whatever reads the value, far outside the page.
 */
static bool
tuple_values_fit(TupleDesc tupdesc, HeapTuple tuple)
{
    HeapTupleHeader htup = tuple->t_data;
    int         natts = HeapTupleHeaderGetNatts(htup);
    bool        hasnull = (htup->t_infomask & HEAP_HASNULL) != 0;
    char       *data = (char *) htup + htup->t_hoff;
    Size        len = tuple->t_len - htup->t_hoff;
    Size        off = 0;
    bool        varwidth = false;
    int         i;

    if (natts > tupdesc->natts ||
        htup->t_hoff != MAXALIGN(htup->t_hoff) ||
        (hasnull && htup->t_hoff < SizeofHeapTupleHeader + BITMAPLEN(natts)))
        return false;

    for (i = 0; i < natts; i++)
    {
        Form_pg_attribute attr = TupleDescAttr(tupdesc, i);
        Size        size;

        if (hasnull && att_isnull(i, htup->t_bits))
            continue;

        if (attr->attlen > 0)
        {
            off = att_align_nominal(off, attr->attalign);
            size = attr->attlen;
        }
        else
        {
            char       *value;

            varwidth = true;
            if (off >= len)
                return false;

            /*
             * Only a short varlena is not aligned; before any other value
             * there are zero bytes up to its alignment.  PostgreSQL releases
             * differ in what they read when that is not so.
             */
            if (attr->attlen == -2 || !VARATT_IS_1B(data + off))
            {
                Size        aligned = att_align_nominal(off, attr->attalign);

                if (aligned != off && data[off] != 0)
                    return false;
                off = aligned;
                if (off >= len)
                    return false;
            }
            value = data + off;

            if (attr->attlen == -2)
            {
                size = strnlen(value, len - off) + 1;
            }
            else if (VARATT_IS_1B_E(value))
            {
                /* Only a TOAST pointer is ever stored in a table. */
                if (len - off < VARHDRSZ_EXTERNAL ||
                    VARTAG_EXTERNAL(value) != VARTAG_ONDISK)
                    return false;
                size = VARSIZE_EXTERNAL(value);
            }
            else if (VARATT_IS_1B(value))
                size = VARSIZE_1B(value);
            else
            {
                if (len - off < VARHDRSZ)
                    return false;
                size = VARSIZE_4B(value);
                /* A compressed value starts with its original size. */
                if (size < (VARATT_IS_4B_C(value) ? 2 * VARHDRSZ : VARHDRSZ))
                    return false;
            }
        }

        if (off > len || size > len - off)
            return false;
        off += size;
    }

    /* Without this flag, heap_getattr() trusts the cached column offsets. */
    return !varwidth || (htup->t_infomask & HEAP_HASVARWIDTH) != 0;
}

/*
 * pg_integrity_checksums_check_tuple_values - validate the layout of a heap
 * tuple before its values are read
 *
 * What a value of a type holds is not checked: the type's send or output
 * function does that as far as it does for any query.  The header must have
 * passed pg_integrity_checksums_check_heap_tuple().
 */
void
pg_integrity_checksums_check_tuple_values(Relation rel, HeapTuple tuple)
{
    if (!tuple_values_fit(RelationGetDescr(rel), tuple))
        ereport(ERROR,
                (errcode(ERRCODE_DATA_CORRUPTED),
                 errmsg("corrupt tuple data in relation \"%s\" at block %u, offset %u",
                        RelationGetRelationName(rel),
                        ItemPointerGetBlockNumber(&tuple->t_self),
                        ItemPointerGetOffsetNumber(&tuple->t_self))));
}

/*
 * mask_line_pointer_hints - clear LP_DEAD hints on an index page with items
 *
 * In an index, LP_DEAD only says "known dead to everyone"; the tuple stays
 * in place until a cleanup removes it.  (In a heap, LP_DEAD is a pruning
 * result and is real state.)
 */
static void
mask_line_pointer_hints(Page page)
{
    OffsetNumber maxoff = PageGetMaxOffsetNumber(page);
    OffsetNumber offnum;

    for (offnum = FirstOffsetNumber; offnum <= maxoff;
         offnum = OffsetNumberNext(offnum))
    {
        ItemId      lp = PageGetItemId(page, offnum);

        if (ItemIdIsDead(lp) && ItemIdHasStorage(lp))
            lp->lp_flags = LP_NORMAL;
    }
}

/*
 * mask_index_hints - clear the hints index scans set on an index page
 *
 * Only B-tree, hash and GiST indexes set hints under a share lock: LP_DEAD
 * on line pointers and a "page has garbage" flag in the special space.  The
 * line pointers are only touched on pages that hold index tuples.  Other
 * pages (metapages, B-tree deleted pages, hash bitmap pages, GiST deleted
 * pages) keep their content between the page header and pd_lower, and every
 * page of other access methods is left as is (GIN posting tree pages, BRIN
 * revmap pages and others are not arrays of line pointers): reading that
 * content as line pointers and clearing bits in it hid real changes from the
 * checksum.
 */
static void
mask_index_hints(Page page, Oid relam)
{
    Size        special_size = PageGetSpecialSize(page);

    if (relam == BTREE_AM_OID &&
        special_size == MAXALIGN(sizeof(BTPageOpaqueData)))
    {
        BTPageOpaque opaque = (BTPageOpaque) PageGetSpecialPointer(page);

        if ((opaque->btpo_flags & (BTP_META | BTP_DELETED)) != 0)
            return;
        mask_line_pointer_hints(page);
        opaque->btpo_flags &= ~BTP_HAS_GARBAGE;
    }
    else if (relam == HASH_AM_OID &&
             special_size == MAXALIGN(sizeof(HashPageOpaqueData)))
    {
        HashPageOpaque opaque = (HashPageOpaque) PageGetSpecialPointer(page);
        uint16      page_type = opaque->hasho_flag & LH_PAGE_TYPE;

        if (page_type != LH_BUCKET_PAGE && page_type != LH_OVERFLOW_PAGE)
            return;
        mask_line_pointer_hints(page);
        opaque->hasho_flag &= ~LH_PAGE_HAS_DEAD_TUPLES;
    }
    else if (relam == GIST_AM_OID &&
             special_size == MAXALIGN(sizeof(GISTPageOpaqueData)))
    {
        GISTPageOpaque opaque = (GISTPageOpaque) PageGetSpecialPointer(page);

        if ((opaque->flags & F_DELETED) != 0)
            return;
        mask_line_pointer_hints(page);
        opaque->flags &= ~F_HAS_GARBAGE;
    }
}

/*
 * index_hole_has_content - does an index page keep its data between pd_lower
 * and pd_upper?
 *
 * Most index pages are arrays of line pointers and tuples, and the space
 * between pd_lower and pd_upper is unused.  A few pages store their content
 * right after the page header without advancing pd_lower, so that space is
 * their data and must be hashed, not cleared:
 *
 * - BRIN range map ("revmap") pages, always: their array of TIDs is the map
 *   from heap ranges to summary tuples.  Clearing it hid any change to the
 *   map, including its corruption, from the physical checksum;
 * - metapages (B-tree, hash, GIN, SP-GiST, BRIN) and hash bitmap pages that
 *   were written before PostgreSQL 11, and GIN posting tree pages written
 *   before 9.4, which did not set pd_lower; a cluster upgraded with
 *   pg_upgrade still has them.  Pages that set pd_lower have a header-sized
 *   pd_lower only when they are empty.
 *
 * PostgreSQL's own page masking for WAL consistency checks makes a similar
 * distinction (brin_mask(), gin_mask(), spg_mask()).
 */
static bool
index_hole_has_content(Page page, Oid relam)
{
    Size        special_size = PageGetSpecialSize(page);
    bool        lower_unset = ((PageHeader) page)->pd_lower <= SizeOfPageHeaderData;

    switch (relam)
    {
        case BRIN_AM_OID:
            if (special_size != MAXALIGN(sizeof(BrinSpecialSpace)))
                return false;
            return BRIN_IS_REVMAP_PAGE(page) ||
                (BRIN_IS_META_PAGE(page) && lower_unset);
        case BTREE_AM_OID:
            if (special_size != MAXALIGN(sizeof(BTPageOpaqueData)))
                return false;
            return lower_unset &&
                (((BTPageOpaque) PageGetSpecialPointer(page))->btpo_flags & BTP_META) != 0;
        case HASH_AM_OID:
            if (special_size != MAXALIGN(sizeof(HashPageOpaqueData)))
                return false;
            return lower_unset &&
                (((HashPageOpaque) PageGetSpecialPointer(page))->hasho_flag &
                 (LH_META_PAGE | LH_BITMAP_PAGE)) != 0;
        case GIN_AM_OID:
            if (special_size != MAXALIGN(sizeof(GinPageOpaqueData)))
                return false;
            return lower_unset &&
                (GinPageIsData(page) ||
                 (GinPageGetOpaque(page)->flags & GIN_META) != 0);
        case SPGIST_AM_OID:
            if (special_size != MAXALIGN(sizeof(SpGistPageOpaqueData)))
                return false;
            return lower_unset && SpGistPageIsMeta(page);
        default:
            return false;
    }
}

/*
 * pg_integrity_checksums_mask_page - copy a page without its unstable state
 *
 * A page in shared buffers carries state that changes although nothing about
 * its content changed, so hashing the raw bytes made physical checksums
 * depend on who read the page first and on whether it was evicted:
 *
 * - pd_checksum is set on a private copy when the buffer is written out
 *   (PageSetChecksumCopy), so the value in shared buffers is stale until the
 *   page is evicted and read again;
 * - pd_lsn moves when setting a hint bit emits a full-page image;
 * - pd_prune_xid and the pd_flags hint bits are set and cleared
 *   opportunistically;
 * - B-tree, hash and GiST index scans mark line pointers LP_DEAD and set
 *   "page has garbage" flags under a share lock, as hints;
 * - heap (TOAST) tuples get their infomask hint bits set by readers;
 * - the unused space between pd_lower and pd_upper is not guaranteed to be
 *   zero: page compaction (e.g. B-tree deletion, heap pruning) leaves stale
 *   bytes there, while replaying a full-page image after crash recovery
 *   (which removes the "hole") zeroes it.  Index pages that keep their data
 *   in that space are the exception; see index_hole_has_content().
 *
 * Copy BLCKSZ bytes of "page" into "dst" and clear that state in the copy.
 * Bits outside PD_VALID_FLAG_BITS are kept, so a corrupt header still changes
 * the checksum.  Line pointers and tuples are only touched when the header
 * passes the sanity checks; otherwise the raw copy is hashed.
 */
void
pg_integrity_checksums_mask_page(Page page, char *dst, ChecksumPageKind kind,
                                 Oid relam)
{
    PageHeader  phdr = (PageHeader) dst;
    OffsetNumber maxoff;
    OffsetNumber offnum;

    memcpy(dst, page, BLCKSZ);

    if (PageIsNew((Page) dst))
        return;

    memset(&phdr->pd_lsn, 0, sizeof(phdr->pd_lsn));
    phdr->pd_checksum = 0;
    phdr->pd_prune_xid = InvalidTransactionId;
    phdr->pd_flags &= ~PD_VALID_FLAG_BITS;

    if (!pg_integrity_checksums_page_header_sane(page))
        return;

    if (kind == CHECKSUM_PAGE_INDEX)
    {
        /* Unused space has no defined content; see the header comment. */
        if (!index_hole_has_content((Page) dst, relam))
            memset(dst + phdr->pd_lower, 0, phdr->pd_upper - phdr->pd_lower);
        mask_index_hints((Page) dst, relam);
        return;
    }

    /* The hole between pd_lower and pd_upper has no defined content. */
    memset(dst + phdr->pd_lower, 0, phdr->pd_upper - phdr->pd_lower);

    maxoff = PageGetMaxOffsetNumber((Page) dst);

    for (offnum = FirstOffsetNumber; offnum <= maxoff;
         offnum = OffsetNumberNext(offnum))
    {
        ItemId      lp = PageGetItemId((Page) dst, offnum);

        if (ItemIdIsNormal(lp) &&
            pg_integrity_checksums_item_is_sane((Page) dst, lp) &&
            ItemIdGetLength(lp) >= SizeofHeapTupleHeader)
        {
            HeapTupleHeader htup = (HeapTupleHeader) PageGetItem((Page) dst, lp);

            htup->t_infomask &= ~HEAP_HINT_BITS;
        }
    }
}

/*
 * scan_relation_raw_pages - checksum a relation as a sequence of raw pages
 *
 * Used for TOAST relations, which are checksummed page by page rather than
 * through the visible-tuple path.  Pages are hashed through
 * pg_integrity_checksums_mask_page(), so hint bits and the stale in-buffer
 * pd_checksum do not leak into the result.
 */
void
scan_relation_raw_pages(Relation rel, BlockNumber start, BlockNumber end,
                        ChecksumAlgo algo, ChecksumAggregate *agg)
{
    BufferAccessStrategy bstrategy = GetAccessStrategy(BAS_BULKREAD);
    ChecksumBlockSource src;
    ChecksumBlockReader reader;
    Buffer      buffer;
    PGAlignedBlock masked;

    checksum_block_source_range(&src, start, end);
    checksum_block_reader_begin(&reader, rel, &src, bstrategy);

    while ((buffer = checksum_block_reader_next(&reader)) != InvalidBuffer)
    {
        BlockNumber blkno = BufferGetBlockNumber(buffer);
        uint64      page_hash;

        LockBuffer(buffer, BUFFER_LOCK_SHARE);
        pg_integrity_checksums_mask_page(BufferGetPage(buffer), masked.data,
                                         CHECKSUM_PAGE_HEAP, InvalidOid);
        UnlockReleaseBuffer(buffer);

        /* Hash the private copy; the content lock was only needed for it. */
        page_hash = hash_bytes_algo(0, masked.data, BLCKSZ, algo);
        page_hash = combine_hash(page_hash, blkno, algo);

        checksum_agg_add(agg, page_hash);

        if ((blkno & 63) == 0)
            CHECK_FOR_INTERRUPTS();
    }

    checksum_block_reader_end(&reader);
    FreeAccessStrategy(bstrategy);
}
