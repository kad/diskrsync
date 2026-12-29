diskrsync -- rsync for block devices and disk images
===

This is a utility for remote backup of disk image files or devices. It uses ssh as a transport
and tries to minimise the amount of data transferred. This is done by building a Merkle tree of
[blake2](https://blake2.net/) hashes on both the source and the target hosts and then
traversing the tree only transmitting those blocks where the hashes differ.

It is important that the source file does not change during the process. Typically this would
be achieved by creating an LVM snapshot or by freezing the VM if that's not possible.

By default the resulting file is compressed using the [spgz](https://github.com/dop251/spgz) library (this can be disabled by
using --no-compress flag). Note this only works on filesystems that support punching holes in
files like xfs or ext4.

The utility handles sparse files (or just files with a lot of zeros) efficiently. The resulting
file will be sparse (even if not compressed).

Size changes are also supported (both shrinks and expansions).

Installation
---
1. Install Go 1.26 or newer (see [installation instructions](https://go.dev/doc/install)).

2. Build and install from a checkout of this repository:
```shell
make build
sudo cp bin/diskrsync /usr/local/bin
```

3. Make sure the binary is copied to the remote machine as well.
If the remote machine has a different CPU or OS, cross-compile for it:
```shell
GOOS=linux GOARCH=arm make build
```
`make snapshot` (requires [GoReleaser](https://goreleaser.com/)) builds archives for all release platforms into `dist/`.


Usage examples
---

A `:` marks a remote path only if no `/` comes before it, so write `./a:b` for a local file with a colon
in its name (or `./:b` if it starts with one; an empty host is an error). Remote paths are passed to the remote shell literally, apart from a leading `~/` or `~user/`:
variables and wildcards in them are not expanded.

```shell
diskrsync /dev/vg00/lv_snap ruser@backuphost:/mnt/backup/disk
```

This ensures that /mnt/backup/disk is up-to-date with the LV snapshot. The file will be compressed
using spgz and can be recovered using the following command:

```shell
spgz -x /mnt/backup/disk /dev/vg00/....
```



```shell
diskrsync --verbose --no-compress --ssh-flags="-i id_file" /var/lib/libvirt/images/disk.img ruser@rbackuphost:/mnt/backup/
```

This ensures that /mnt/backup/disk.img is up-to-date with the source file.
