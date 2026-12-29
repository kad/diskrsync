# Audit findings and next steps (2026-12-29)

## Bugs

All of these predate the Go 1.26 modernization. "Reproduced" means observed by running the code; "read" means found by reading it only.

| # | Severity | Finding | Where | Evidence |
|---|----------|---------|-------|----------|
| 1 | Fixed (was High) | Local to local: a source error that wraps `io.EOF` is ignored. Exit code 0, target incomplete. Seen with a sysfs file that reports 4096 bytes and reads 0; a source that shrinks mid-run should behave the same. | `diskrsync/main.go` `doCmd` (EOF filtering) | reproduced |
| 2 | Fixed (was High) | Same failing source with an existing target: hangs. The failed side stops reading its pipe, so the other side blocks writing. | `diskrsync/main.go` `localProc.run` | reproduced |
| 3 | Fixed (was High) | Remote paths are not quoted for the remote shell. `host:/dir/x y` writes to `/dir/x`; shell metacharacters run on the remote. | `remoteProc.Start` | space reproduced |
| 4 | Fixed (was Medium) | Any `:` means remote, so local paths such as `/dev/disk/by-path/pci-0000:00:1f.2-ata-1` fail. | `split` | reproduced with `./a:b` |
| 5 | Fixed (was Medium) | Remote source into a directory: `host:file dir/` builds the target `dir/host:file`, which is then parsed as remote host `dir/host`. | `doCmd` `filepath.Base` | reproduced (stand-in ssh) |
| 6 | Medium | `--verbose` with an empty source hangs after the transfer. | progress bar with total 0 | reproduced |
| 7 | Medium | Block device target larger than the source: the final `Truncate` should fail with `EINVAL` after all data is written. | `sync.go` `Target` | read |
| 8 | Fixed (was Medium) | `Target` returns success if the stream ends early during the tail. There is no check that it received the announced size. | `sync.go` `Target` tail loop | reproduced (library) |
| 9 | Fixed (was Medium) | Target is never fsynced, so success is reported while data may only be in the page cache. | `doTarget` | read |
| 10 | Low | With `--verbose`, `cmd.Wait` can close the stderr pipe before it is drained, losing remote error messages. | `remoteProc` | read |
| 11 | Low | Size from the peer is not validated (negative values accepted). | `readHeader` | reproduced (library) |
| 12 | Fixed (was Low) | `--ssh-flags` splits on single spaces (double space gives an empty argument); a host starting with `-` is taken as an ssh option. | `remoteProc.Start` | read |

## Upstream issues

| Issue | Verdict |
|-------|---------|
| [#20](https://github.com/dop251/diskrsync/issues/20) read errors, assume zeros | Do. Valuable for failing disks. |
| [#29](https://github.com/dop251/diskrsync/issues/29), [#26](https://github.com/dop251/diskrsync/issues/26) help text, how the remote binary is found | Do. Small: make `-h` match the usage text, document `--cmd-path`. |
| [#27](https://github.com/dop251/diskrsync/issues/27) block device to block device | Already supported; fix bug 7 and add a README example. |
| [#16](https://github.com/dop251/diskrsync/issues/16) stalled connections | Document `--ssh-flags="-o ServerAliveInterval=30"`. |
| [#22](https://github.com/dop251/diskrsync/issues/22) consistency check | Maybe: a compare-only mode that reports differing blocks and writes nothing. |
| [#10](https://github.com/dop251/diskrsync/issues/10) smaller blocks on large disks | Maybe: a max-blocks option. Both ends must use the same value; memory grows with it. |
| [#15](https://github.com/dop251/diskrsync/issues/15) offset/size, [#19](https://github.com/dop251/diskrsync/issues/19) append before checking | Later, only if resuming large transfers matters to you. |
| [#23](https://github.com/dop251/diskrsync/issues/23) ext4 16 TiB file limit | Skip: filesystem limit. |
| [#18](https://github.com/dop251/diskrsync/issues/18) Windows, [#24](https://github.com/dop251/diskrsync/issues/24) TLS | Skip. It compiles for Windows (untested); TLS users can use the library. |

## Next steps

Each fix gets a test; `diskrsync/` has none today.

1. Data safety: bugs 1, 2, 8, 9. For 1, report an EOF error when no other error explains it. For 2, close the failed side's read pipe.
2. Path and CLI handling: bugs 3, 4, 5, 12. Treat `:` as remote only if no `/` comes before it, as rsync does. Quoting must keep `~/` working.
3. Remaining bugs 6, 7, 10, 11, plus help text and README (#29, #26, #27, #16).
4. `--skip-read-errors` (#20), off by default: read at explicit offsets, zero only the failed blocks, report them, exit non-zero.
5. Optional: compare-only mode (#22), max-blocks (#10).
