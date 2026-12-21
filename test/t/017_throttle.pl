
# Copyright (c) 2026, PostgreSQL Global Development Group
#
# pg_integrity_checksums.max_read_rate limits how fast scans read from
# storage, serial and parallel ones, without changing their results.

use strict;
use warnings FATAL => 'all';

use PostgreSQL::Test::Utils;
use Test::More;
use PostgreSQL::Test::Cluster;
use Time::HiRes qw(time);

my $node = PostgreSQL::Test::Cluster->new('throttle');
$node->init(extra => ['--data-checksums']);
$node->append_conf('postgresql.conf', qq{
autovacuum = off
shared_buffers = 32MB
max_parallel_workers = 4
});
$node->start;
$node->safe_psql('postgres', q{
    CREATE EXTENSION pg_integrity_checksums;
    CREATE TABLE plain (id integer, pad text) WITH (fillfactor = 50);
    INSERT INTO plain SELECT g, repeat('x', 1000) FROM generate_series(1, 2000) g;
    -- Almost all of this table is in its TOAST table.
    CREATE TABLE toasted (id integer, big text);
    ALTER TABLE toasted ALTER COLUMN big SET STORAGE EXTERNAL;
    INSERT INTO toasted SELECT g, repeat('y', 500000) FROM generate_series(1, 8) g;
    -- Set the hint bits, so that every scan below reads the same pages.
    VACUUM;
    CHECKPOINT;
});

# Run a query with nothing in shared buffers; return its result and duration.
sub cold
{
    my ($settings, $query) = @_;
    $node->restart;
    # The connection and the catalogs are not part of the measured time.
    my $out = $node->safe_psql('postgres', qq{
        $settings
        SELECT count(*) > 0 FROM pg_proc;
        SELECT clock_timestamp() AS started \\gset
        SELECT ($query) AS result \\gset
        SELECT :'result', extract(epoch FROM clock_timestamp() - :'started');
    });
    my ($result, $seconds) = (split /\n/, $out)[-1] =~ /^(.*)\|(.*)$/;
    return ($result, $seconds);
}

# 4 MB at 4 MB/s take about a second.  Only the lower bound is checked: a
# busy machine can be slower.
foreach my $case (
    [ 'table', 'plain', q{SELECT pg_table_logical_checksum('plain')} ],
    [ 'physical', 'plain', q{SELECT pg_table_physical_checksum('plain')} ],
    [ 'TOAST', 'toasted', q{SELECT pg_table_logical_checksum('toasted')} ],
    [ 'verification', 'plain', q{SELECT count(*) FROM pg_relation_page_checksum_status('plain', include_ok => true)} ])
{
    my ($name, $table, $query) = @$case;
    my $size = $node->safe_psql('postgres', "SELECT pg_table_size('$table')");
    my $min = 0.8 * $size / (4 * 1024 * 1024);
    cmp_ok($min, '>', 0.7, "$name: the table is large enough");

    my ($expected) = cold('', $query);
    my ($result, $seconds) =
      cold(q{SET pg_integrity_checksums.max_read_rate = '4MB';}, $query);
    is($result, $expected, "$name: same result with a limit");
    cmp_ok($seconds, '>=', $min, "$name: the limit holds");
    note("$name: $seconds s, at least $min s expected");

    next if $name eq 'verification';
    ($result, $seconds) = cold(q{
        SET pg_integrity_checksums.max_read_rate = '4MB';
        SET pg_integrity_checksums.workers = 3;}, $query);
    is($result, $expected, "$name: same result in parallel");
    cmp_ok($seconds, '>=', $min, "$name: the limit is for all processes together");
}

# The last block of a fork counts: most of these relations have only one.
$node->safe_psql('postgres', q{
    DO $$ BEGIN
        FOR i IN 1..200 LOOP
            EXECUTE format('CREATE TABLE small_%s AS SELECT 1 AS id', i);
        END LOOP;
    END $$;
    CHECKPOINT;
});
my (undef, $small_seconds) = cold(
    q{SET pg_integrity_checksums.max_read_rate = '1MB';},
    q{SELECT count(*) FROM pg_class c
      CROSS JOIN LATERAL pg_relation_page_checksum_status(c.oid::regclass, 'main', true) s
      WHERE c.relname LIKE 'small%'});
cmp_ok($small_seconds, '>=', 0.8 * 200 * 8192 / (1024 * 1024),
    'verification of many small relations: the limit holds');

# The same with a statement for each relation, as the CLI does it.  A block
# takes 8 ms at this rate, which is too short to sleep for.
$node->restart;
my $statements_out = $node->safe_psql('postgres', q{
    SET pg_integrity_checksums.max_read_rate = '1MB';
    SELECT count(*) > 0 FROM pg_proc;
    SELECT clock_timestamp() AS started \gset
    SELECT format('SELECT pg_table_logical_checksum(%L) IS NULL', oid::regclass)
    FROM pg_class WHERE relname LIKE 'small%' \gexec
    SELECT extract(epoch FROM clock_timestamp() - :'started');
});
cmp_ok((split /\n/, $statements_out)[-1], '>=', 0.8 * 200 * 8192 / (1024 * 1024),
    'a statement for each small relation: the limit holds');

# A sleeping scan can be cancelled, and leaves no debt to the next one: at
# 8 kB per second it has read about a minute ahead.
my $toast_read = q{SELECT coalesce(toast_blks_read, 0)
    FROM pg_statio_user_tables WHERE relname = 'toasted'};
$node->restart;
my $read_before = $node->safe_psql('postgres', $toast_read);
my $start = time;
my ($ret, $stdout, $stderr) = $node->psql('postgres', q{
    SET pg_integrity_checksums.max_read_rate = '8kB';
    SET statement_timeout = '500ms';
    SELECT pg_table_logical_checksum('toasted');
    RESET statement_timeout;
    SET pg_integrity_checksums.max_read_rate = '1GB';
    SELECT pg_table_logical_checksum('plain') IS NOT NULL;
}, on_error_stop => 0);
like($stderr, qr/canceling statement due to statement timeout/,
    'a sleeping scan can be cancelled');
is($stdout, 't', 'the next scan runs');
cmp_ok(time - $start, '<', 30, 'and does not wait for the cancelled one');

# All 8 rows of the table are on one page, with about 62 TOAST blocks each.
# The scan sleeps after the first row, not after the page.
# Not poll_query_until(): on Windows it compares with a \r in the output.
my $read_after = $read_before;
foreach my $attempt (1 .. 1800)
{
    $read_after = $node->safe_psql('postgres', $toast_read);
    last if $read_after > $read_before;
    Time::HiRes::sleep(0.1);
}
cmp_ok($read_after, '>', $read_before, 'the statistics show the scan');
cmp_ok($read_after - $read_before, '<', 200,
    'the scan sleeps between the rows of a page');

# In a database scan one participant reads the only large table.  When the
# others have run out of work it gets the whole rate, not a quarter of it.
$node->safe_psql('postgres', 'DROP TABLE toasted');
my $database = q{SELECT pg_database_physical_checksum()};
my ($serial, $serial_seconds) =
  cold(q{SET pg_integrity_checksums.max_read_rate = '2MB';}, $database);
my ($parallel, $parallel_seconds) = cold(q{
    SET pg_integrity_checksums.max_read_rate = '2MB';
    SET pg_integrity_checksums.workers = 3;}, $database);
is($parallel, $serial, 'database: same result in parallel');
cmp_ok($parallel_seconds, '<', 2 * $serial_seconds + 1,
    'database: finished participants leave their share to the others');
note("database: serial $serial_seconds s, parallel $parallel_seconds s");

$node->stop;
done_testing();
