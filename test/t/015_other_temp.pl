# Copyright (c) 2026, PostgreSQL Global Development Group
#
# The rows of a temporary table are in the local buffers of its session.  The
# checksum functions of another session must refuse the table: on PostgreSQL
# 17 and later a scan through a read stream does not, and they used to return
# the checksum of the file, that of an empty table.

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

my $node = PostgreSQL::Test::Cluster->new('other_temp');
$node->init;
$node->start;
$node->safe_psql('postgres', 'CREATE EXTENSION pg_integrity_checksums');

my $owner = $node->background_psql('postgres');
$owner->query_safe(
    q{CREATE TEMP TABLE tmp_t (id int PRIMARY KEY, v text);
      INSERT INTO tmp_t SELECT g, 'x' || g FROM generate_series(1, 1000) g;});
my $tab = $owner->query_safe(q{SELECT 'tmp_t'::regclass::oid});
my $idx = $owner->query_safe(q{SELECT 'tmp_t_pkey'::regclass::oid});
$tab =~ s/\s+//g;
$idx =~ s/\s+//g;

foreach my $call (
    "pg_table_logical_checksum($tab)",
    "pg_table_logical_checksum($tab, 'xxh3')",
    "pg_table_physical_checksum($tab)",
    "pg_tuple_logical_checksum($tab, '(0,1)')",
    "pg_tuple_physical_checksum($tab, '(0,1)')",
    "pg_cell_checksum($tab, '(0,1)', 1)",
    "pg_table_bucket_checksums($tab, 4)",
    "pg_table_row_checksums($tab, 4, NULL)",
    "pg_table_block_checksums($tab)",
    "pg_index_logical_checksum($idx)",
    "pg_index_physical_checksum($idx)")
{
    my ($ret, $stdout, $stderr) = $node->psql('postgres', "SELECT $call");
    isnt($ret, 0, "$call fails");
    like($stderr, qr/cannot access temporary tables of other sessions/,
        "$call names the reason");
}

# The session itself can read it, and the database scan leaves it out.
like($owner->query_safe(q{SELECT count(*) FROM pg_table_row_checksums('tmp_t', 1, NULL)}),
    qr/1000/, 'the owning session reads its table');
is($node->safe_psql('postgres',
        "SELECT count(*) FROM pg_database_logical_checksums() WHERE relid IN ($tab, $idx)"),
    '0', 'the database scan leaves it out');

$owner->quit;
$node->stop;
done_testing();
