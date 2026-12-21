# Copyright (c) 2026, PostgreSQL Global Development Group
#
# pg_integrity_checksums_progress() shows the checksum scans that run in
# other sessions: the blocks of a relation scan and the relations of a
# database scan, and nothing once they are done.

use strict;
use warnings FATAL => 'all';

use PostgreSQL::Test::Utils;
use Test::More;
use PostgreSQL::Test::Cluster;
use Time::HiRes qw(usleep);

my $pg_config_version = qx{pg_config --version};
my ($pg_major) = $pg_config_version =~ /(\d+)/;
# PostgreSQL::Test::BackgroundPsql appeared in PostgreSQL 16.
plan skip_all => 'needs PostgreSQL 16 or later for BackgroundPsql'
  if !defined($pg_major) || $pg_major < 16;

my $node = PostgreSQL::Test::Cluster->new('progress');
# auth_extra lets the extra role log in where the default is SSPI (Windows).
$node->init(auth_extra => ['--create-role', 'progress_other']);
$node->start;
$node->safe_psql('postgres', q{
    CREATE EXTENSION pg_integrity_checksums;
    -- A slow index expression makes the logical index checksum take a while.
    CREATE FUNCTION slow_id(integer) RETURNS integer IMMUTABLE
        LANGUAGE plpgsql AS 'BEGIN PERFORM pg_sleep(0.02); RETURN $1; END';
    CREATE TABLE slow (id integer) WITH (fillfactor = 10);
    INSERT INTO slow SELECT g FROM generate_series(1, 200) g;
    CREATE INDEX slow_idx ON slow (slow_id(id));
    CREATE TABLE locked (id integer);
    CREATE ROLE progress_other LOGIN;
});
my $nblocks = $node->safe_psql('postgres',
    "SELECT pg_relation_size('slow') / current_setting('block_size')::int");
cmp_ok($nblocks, '>', 2, 'the slow table has several blocks');

# Poll until $sql returns a line matching $re; return the last output.
sub poll_progress
{
    my ($sql, $re, $user) = @_;
    my $out = '';
    foreach my $i (1 .. 10 * $PostgreSQL::Test::Utils::timeout_default)
    {
        $out = $node->safe_psql('postgres', $sql,
            defined($user) ? (extra_params => [ '-U', $user ]) : ());
        $out =~ s/\r//g;
        return $out if $out =~ $re;
        usleep(50_000);
    }
    return $out;
}

# A relation scan.
my $s = $node->background_psql('postgres');
$s->query_until(qr/started/,
    "\\echo started\nSELECT pg_index_logical_checksum('slow_idx');\n");

my $out = poll_progress(q{
    SELECT scan, relid::regclass, blocks_total, blocks_done > 0,
           relations_total IS NULL
      FROM pg_integrity_checksums_progress()
}, qr/^relation\|slow\|\d+\|t\|t$/m);
like($out, qr/^relation\|slow\|$nblocks\|t\|t$/m,
    'a relation scan reports its table and blocks');

# Another role sees that a scan runs, not what it reads.
$out = poll_progress(q{
    SELECT pid IS NOT NULL, scan IS NULL, relid IS NULL
      FROM pg_integrity_checksums_progress()
}, qr/^t\|t\|t$/m, 'progress_other');
like($out, qr/^t\|t\|t$/m, 'other roles see the pid only');

$s->query_safe('SELECT 1');
is($node->safe_psql('postgres',
        'SELECT count(*) FROM pg_integrity_checksums_progress()'),
    '0', 'nothing is reported once the scan is done');

# A database scan, held up by a lock on one of its tables.
my $locker = $node->background_psql('postgres');
$locker->query_safe('BEGIN');
$locker->query_safe('LOCK TABLE locked IN ACCESS EXCLUSIVE MODE');
$s->query_until(qr/started/,
    "\\echo started\nSELECT pg_database_logical_checksum();\n");

$out = poll_progress(q{
    SELECT scan, relations_total, relations_done < relations_total
      FROM pg_integrity_checksums_progress()
}, qr/^database\|\d+\|t$/m);
like($out, qr/^database\|[3-9]\|t$/m,
    'a database scan reports its relations');

$locker->query_safe('COMMIT');
$s->query_safe('SELECT 1');
is($node->safe_psql('postgres',
        'SELECT count(*) FROM pg_integrity_checksums_progress()'),
    '0', 'nothing is reported once the database scan is done');

# A parallel database scan splits the blocks of a large relation: several
# processes scan the index at once.  A whole relation is locked by the one
# participant that got it.
$node->safe_psql('postgres', q{
    -- Slow only while progress_test.delay is set, not when the indexes are built.
    CREATE FUNCTION slow_safe(integer) RETURNS integer IMMUTABLE PARALLEL SAFE
        LANGUAGE plpgsql AS $$
    BEGIN
        PERFORM pg_sleep(coalesce(nullif(current_setting('progress_test.delay', true), ''), '0')::float8);
        RETURN $1;
    END $$;
    CREATE TABLE large (id integer, data text) WITH (fillfactor = 10);
    INSERT INTO large SELECT g, repeat('x', 700) || g FROM generate_series(1, 5000) g;
    CREATE INDEX large_idx ON large (slow_safe(id));
});
$node->safe_psql('postgres',
    join('', map { "CREATE TABLE small_$_ AS SELECT $_ AS id;\n" .
                   "CREATE INDEX small_idx_$_ ON small_$_ (slow_safe(id));\n" } 1 .. 20));
$s->query_safe('SET progress_test.delay = 0.002');
$s->query_safe('SET pg_integrity_checksums.workers = 4');
$s->query_until(qr/started/, q{\echo started
SELECT count(*) FROM pg_database_logical_checksums(relations => ARRAY(
    SELECT oid::regclass FROM pg_class WHERE relname ~ '^(large|large_idx|small_\d+)$'));
});
# The small relations were done in the parallel part, by all participants.
$out = poll_progress(q{
    SELECT (SELECT count(DISTINCT pid) > 1 FROM pg_locks
             WHERE relation = 'large_idx'::regclass),
           relations_total, relations_done >= 20
      FROM pg_integrity_checksums_progress()
}, qr/^t\|22\|t$/m);
like($out, qr/^t\|22\|t$/m,
    'a large index is split, and the relations before it count as done');
$s->query_safe('SELECT 1');

# While relations are handed out, those of the workers count too.  Each index
# takes long enough for every participant to get some.  The scan waits for the
# table of the last one: all but it and one per worker are known to be done.
my $last = $node->safe_psql('postgres', q{
    SELECT i.indrelid::regclass
      FROM pg_class c JOIN pg_index i ON i.indexrelid = c.oid
     WHERE c.relname ~ '^small_idx_\d+$'
     ORDER BY c.ctid DESC LIMIT 1});
$locker->query_safe('BEGIN');
$locker->query_safe("LOCK TABLE $last IN ACCESS EXCLUSIVE MODE");
$s->query_safe('SET progress_test.delay = 0.2');
$s->query_until(qr/started/, q{\echo started
SELECT count(*) FROM pg_database_logical_checksums(relations => ARRAY(
    SELECT oid::regclass FROM pg_class WHERE relname ~ '^small_idx_\d+$'));
});
$out = poll_progress(q{
    SELECT relations_total, relations_done BETWEEN 15 AND 19
      FROM pg_integrity_checksums_progress()
}, qr/^20\|t$/m);
like($out, qr/^20\|t$/m,
    'a parallel database scan reports the relations of its workers');
$locker->query_safe('COMMIT');
$s->query_safe('SELECT 1');
$s->query_safe('RESET pg_integrity_checksums.workers');

# A scan inside a command that reports progress of its own (COPY) leaves
# that command's progress alone.
$s->query_until(qr/started/,
    "\\echo started\nCOPY (SELECT pg_index_logical_checksum('slow_idx')) TO STDOUT;\n");
$out = poll_progress(q{
    SELECT (SELECT count(*) FROM pg_stat_progress_copy) || ':' ||
           (SELECT count(*) FROM pg_integrity_checksums_progress())
}, qr/^1:0$/m);
is($out, '1:0', 'a scan inside COPY does not replace its progress');
$s->query_safe('SELECT 1');

$s->quit;
$locker->quit;
$node->stop;

done_testing();
