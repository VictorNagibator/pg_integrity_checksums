
# Copyright (c) 2026, PostgreSQL Global Development Group
#
# A tuple whose header or value lengths are damaged is reported as an error by
# every checksum that reads its values.  They used to follow a wrong length out
# of the page and crash the server.  test/fuzz looks for more such cases.

use strict;
use warnings FATAL => 'all';

use PostgreSQL::Test::Utils;
use Test::More;
use PostgreSQL::Test::Cluster;

my $node = PostgreSQL::Test::Cluster->new('corrupt_tuple');
my ($pg_major) = qx{pg_config --version} =~ /(\d+)/;
# The test writes to the data files directly; no page checksum to fix up.
$node->init(extra => $pg_major >= 18 ? ['--no-data-checksums'] : []);
$node->append_conf('postgresql.conf', 'autovacuum = off');
$node->start;
$node->safe_psql('postgres', 'CREATE EXTENSION pg_integrity_checksums');

my $little_endian = pack('S', 1) eq pack('v', 1);

# The table is (id integer, t text, n numeric), and the only tuple is damaged
# by a function that gets the page and the offset of the tuple in it.  The
# header is 24 bytes long, so t starts at byte 28 of the tuple.
my %damage = (
    # A 4-byte header that says 1 GB.
    long_value => sub {
        my ($page, $tup) = @_;
        substr($$page, $tup + 28, 4) =
          $little_endian ? pack('V', 0xFFFFFFFC) : pack('N', 0x3FFFFFFF);
    },
    # A header of a TOAST pointer with an unknown tag.
    bad_pointer => sub {
        my ($page, $tup) = @_;
        substr($$page, $tup + 28, 2) = pack('CC', $little_endian ? 0x01 : 0x80, 99);
    },
    # t_infomask2: more columns than the table has.
    many_columns => sub {
        my ($page, $tup) = @_;
        substr($$page, $tup + 18, 2) = pack('S', 1000);
    },
    # t_infomask: the flag that a value has a variable length is gone.
    no_varwidth => sub {
        my ($page, $tup) = @_;
        my $mask = unpack('S', substr($$page, $tup + 20, 2));
        substr($$page, $tup + 20, 2) = pack('S', $mask & ~0x0002);
    },
);
# The line pointer is a bit field: lp_off:15, lp_flags:2, lp_len:15.
$damage{empty_item} = sub {
    my ($page) = @_;
    my $lp = unpack('V', substr($$page, 24, 4));
    substr($$page, 24, 4) = pack('V', $lp & 0x1FFFF);
} if $little_endian;

my %path;
foreach my $table (sort keys %damage)
{
    $node->safe_psql('postgres', qq{
        CREATE TABLE $table (id integer, t text, n numeric);
        INSERT INTO $table VALUES (1, 'some text', 1.5);
        CREATE INDEX ${table}_idx ON $table (id);
    });
    $path{$table} = $node->data_dir . '/'
      . $node->safe_psql('postgres', "SELECT pg_relation_filepath('$table')");
}
$node->stop;

foreach my $table (sort keys %damage)
{
    open(my $fh, '+<', $path{$table}) or die "open $path{$table}: $!";
    binmode $fh;
    sysread($fh, my $page, 8192) == 8192 or die "read: $!";
    # The first tuple of a page ends where pd_special begins.
    my $upper = unpack('S', substr($page, 14, 2));
    $damage{$table}->(\$page, $upper);
    sysseek($fh, 0, 0) or die "seek: $!";
    syswrite($fh, $page) == 8192 or die "write: $!";
    close($fh);
}
$node->start;

foreach my $table (sort keys %damage)
{
    foreach my $query (
        "pg_table_logical_checksum('$table')",
        "pg_tuple_logical_checksum('$table', '(0,1)')",
        "pg_cell_checksum('$table', '(0,1)', 3)",
        "pg_index_logical_checksum('${table}_idx')",
        "(SELECT count(*) FROM pg_table_bucket_checksums('$table', 4))",
        "(SELECT count(*) FROM pg_table_row_checksums('$table'))",
        "(SELECT count(*) FROM pg_table_block_checksums('$table'))")
    {
        my ($ret, $stdout, $stderr) = $node->psql('postgres', "SELECT $query");
        like($stderr,
            qr/ERROR: +corrupt (?:tuple data|line pointer) in relation "$table" at block 0, offset 1/,
            "$table: $query");
    }

    # The physical checksum hashes the bytes; it needs only a valid item.
    my ($ret, $stdout, $stderr) =
      $node->psql('postgres', "SELECT pg_table_physical_checksum('$table')");
    if ($table eq 'empty_item')
    {
        like($stderr, qr/corrupt line pointer/, "$table: physical checksum");
    }
    else
    {
        like($stdout, qr/^-?\d+$/, "$table: physical checksum");
    }
}
unlike(slurp_file($node->logfile), qr/terminated by signal|TRAP:/,
    'no backend crashed');

$node->stop;
done_testing();
