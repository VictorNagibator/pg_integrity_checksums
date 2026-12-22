# Copyright (c) 2026, PostgreSQL Global Development Group
#
# With strict = off a database scan skips a relation that it cannot lock
# within lock_timeout, and goes on.  The lock used to be taken outside the
# subtransaction that isolates errors, so the timeout aborted the scan.

use strict;
use warnings FATAL => 'all';

use PostgreSQL::Test::Utils;
use Test::More;
use PostgreSQL::Test::Cluster;

my $pg_config_version = qx{pg_config --version};
my ($pg_major) = $pg_config_version =~ /(\d+)/;
# PostgreSQL::Test::BackgroundPsql appeared in PostgreSQL 16.
plan skip_all => 'needs PostgreSQL 16 or later for BackgroundPsql'
  if !defined($pg_major) || $pg_major < 16;

my $node = PostgreSQL::Test::Cluster->new('lock_timeout');
$node->init;
$node->start;
$node->safe_psql('postgres',
    q{CREATE EXTENSION pg_integrity_checksums;
      CREATE TABLE busy (id int PRIMARY KEY);
      CREATE TABLE free (id int PRIMARY KEY);
      INSERT INTO busy VALUES (1);
      INSERT INTO free VALUES (1);});

my $locker = $node->background_psql('postgres');
$locker->query_safe('BEGIN; LOCK TABLE busy IN ACCESS EXCLUSIVE MODE');

my $set = "SET lock_timeout = '100ms'; SET pg_integrity_checksums.strict = off;";
my $rows = 'SELECT rel_name, status FROM %s() ORDER BY rel_name COLLATE "C"';

# Before PostgreSQL 17 a lock timeout in parallel mode ends the scan, so a
# parallel scan leaves the locked relations to the leader.
foreach my $mode ('logical', 'physical')
{
    foreach my $workers (0, 2)
    {
        my $label = "$mode scan, workers = $workers";
        my ($ret, $out, $err) = $node->psql('postgres',
            $set . "SET pg_integrity_checksums.workers = $workers;"
              . sprintf($rows, "pg_database_${mode}_checksums"));
        is($ret, 0, "$label: goes on");
        # The physical scan reads the index without locking its table, and LOCK
        # TABLE does not lock the index.
        my $pkey = $mode eq 'logical' ? 'error' : 'ok';
        is($out, "busy|error\nbusy_pkey|$pkey\nfree|ok\nfree_pkey|ok",
            "$label: reports the locked table only");
        like($err, qr/skipping relation "public\.busy" .*lock timeout/s,
            "$label: warns about the lock and names the table");
    }
}

# No lock is left behind, and no warning about lock ownership.
my ($ret, $out, $err) = $node->psql('postgres',
    "BEGIN; $set SET client_min_messages = warning;"
      . 'SELECT pg_database_logical_checksum() IS NOT NULL;'
      . q{SELECT count(*) FROM pg_locks WHERE pid = pg_backend_pid()
          AND locktype = 'relation' AND relation IN ('free'::regclass, 'free_pkey'::regclass);});
is($out, "t\n0", 'the locks are released after each relation');
unlike($err, qr/own a lock/, 'the locks belong to the caller');

# A lock on an index alone, as REINDEX takes it.  A parallel scan looks at
# every index before it starts its workers, and that must not wait either.
$locker->query_safe('ROLLBACK; BEGIN; REINDEX INDEX busy_pkey');
foreach my $mode ('logical', 'physical')
{
    foreach my $workers (0, 2)
    {
        my $label = "$mode scan, locked index, workers = $workers";
        ($ret, $out, $err) = $node->psql('postgres',
            $set . "SET pg_integrity_checksums.workers = $workers;"
              . sprintf($rows, "pg_database_${mode}_checksums"));
        is($ret, 0, "$label: goes on");
        is($out, "busy|ok\nbusy_pkey|error\nfree|ok\nfree_pkey|ok",
            "$label: reports the index only");
        like($err, qr/skipping relation "public\.busy_pkey" /,
            "$label: the warning names the index");
    }
}

# Strict mode fails, as before.
($ret, $out, $err) = $node->psql('postgres',
    "SET lock_timeout = '100ms'; SELECT pg_database_logical_checksum()");
isnt($ret, 0, 'strict mode fails');
like($err, qr/ERROR:.*lock timeout/, 'with the original error');

$locker->quit;
$node->stop;
done_testing();
