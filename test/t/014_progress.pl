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
