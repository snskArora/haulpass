# haulpass

File sync with a customs desk. Haul -> verify -> record. No pass, no stamp.

Verified file transfer to servers you own, with a terminal UI: files are hauled to the target, read back from its disk at customs, and only those that pass are stamped into the ledger.

**Status: v1.0.** Tested on Linux amd64. The release also carries Linux arm64, macOS and Windows binaries, which compile and have not been run. [CHEATSHEET.md](CHEATSHEET.md) has the commands on one page. [wiki.md](wiki.md) is the full documentation.

## Why another transfer tool

Fast parallel copiers exist (mscp, rclone, qcp). What they leave to you is everything after the copy: proving the bytes on the far disk match the original, remembering that proof, refusing to overwrite, and telling the application that new files arrived. haulpass does the whole sequence:

1. Check the target before a byte moves (required paths, free space, conflicts, duplicates).
2. Send over several SSH connections at once, large files in chunks, with resume.
3. Read every file back from the target's disk and compare it with the hash of the original.
4. Only then move it into place and record it in a ledger.
5. Run hooks (for example a media server library scan).

The server side is the same binary, started over your existing SSH login. There is no daemon and no open port.

## v1

| Area | What |
|---|---|
| Transfer | parallel SSH connections (password login), chunked large files, resume per chunk, auto-reconnect, bandwidth limit |
| Integrity | one read of the source, read-back verify on the target after dropping the page cache, write-once ledger, choice of sha256 (default), xxh3-128 or BLAKE3 per profile, ledger migration between them, `--repair` for copies that went bad |
| Compression | zstd, in memory only (no temporary files), tested per large file, small files batched and compressed together, automatic off on fast links |
| Safety | conflicts held back while the rest of the haul goes through, one-shot overwrite switch, trash with retention (default 5 days), warning when the same content already exists elsewhere |
| TUI | multi-select file picker, remote browser, queue, live progress, profile switcher, session-only setting changes |
| Files added another way | on-demand scan for untracked and missing files, import after proof against the original |
| `verify` | checks every file against the ledger, on demand; a schedule can be enabled per profile |
| Agent | the same binary as the client, installed over SSH to one or many targets, optional systemd user timer for housekeeping (trash purge, scheduled verify when enabled) |
| Config | one file, several profiles over a shared base, interactive `config create` and `config update` |
| Plugins | `after_haul` hook in the config, built-in Go packages, and plugin programs in any language over a small JSON protocol |
| Extras | `doctor`, dry run, headless mode with machine-readable events, a log file |
| Releases | Linux, macOS and Windows binaries |

## v2

| Area | What |
|---|---|
| SSH key login | keys, also with a passphrase, beside the password login |
| Path probe | measures the path to the target and sets the stream count |
| Receipts | a log on both ends of what was sent, when, and how it was verified |
| Metrics | for node-exporter |
| `ffprobe` check | optional check of media sources before they are sent |
| Embedded agent builds | each release binary carries the Linux agent builds, so client and agent match from any client platform |
| Target-side plugins | mergerfs (pool awareness), btrfs (disk health), preflight checks |
| Ledger formats | other ledger layouts, as plugins |

## v3

| Area | What |
|---|---|
| One-to-many | read and hash once, send to several targets, each verifying on its own |
| Many-to-one and pull | sources on several different machines hauled into one target in a single run; fetch with verification against the ledger |
| QUIC | optional transport for long, lossy links |
| Browser GUI | a second front end on the same engine |
| Branch steering | write to several disks of a pool at once (may be dropped after measuring) |
| Remote to remote | source and target are two different machines, neither of them the one haulpass runs on; the data travels directly between them |

## Build and try

Binaries are on the [releases page](https://github.com/snskArora/haulpass/releases). Or build it:

```bash
go build -o haulpass ./cmd/haulpass
./haulpass haul --to local --root /srv/library -d "videos/trip" -s ~/trip
./haulpass haul --to user@host --root /srv/library -d "videos/trip" -s ~/trip
```

`--to local` targets a folder on the same machine. A remote target needs haulpass on it too: `./haulpass agent install --to user@host` puts it at `~/.local/bin/haulpass` and later upgrades it.

Sources are always on the machine haulpass runs on. For sources on a remote machine, run haulpass there: see [Sources on another machine](wiki.md#sources-on-another-machine).

With a profile, the settings live in the config file:

```bash
./haulpass config create library   # asks for target, root, hash and the rest
./haulpass haul -s ~/trip          # uses the default profile, its dest included
./haulpass haul --profile library -d "videos/other" -s ~/trip
```

| Command | What |
|---|---|
| `haulpass` or `haulpass tui` | the full-screen interface: local files left, target right, queue below. `?` lists the keys |
| `haul` | send, check at customs, stamp. Files already on the target are compared while the others travel. `--dry-run`, `--overwrite`, `--repair`, `--json` |
| `agent install` (alias `upgrade`) | copy this binary to one or more targets, checked before it replaces the old one |
| `customs` (alias `verify`) | check the target's files against the ledger; `--scan` lists files the ledger does not know |
| `import` | stamp files copied another way, after proof against the originals |
| `housekeeping` | purge old trash and abandoned part files; verify when due |
| `doctor` | check that a profile's plugins and target are ready |
| `plugin list`, `plugin check` | what is built in, and try out a plugin program |
| `ledger migrate` | move the ledger to another hash, checking every file against its old hash first; runs as a job on the target |
| `config create`, `update`, `list`, `show`, `use`, `example`, `path` | profiles |

`go test ./...` runs the tests.

## Code

| Package | README |
|---|---|
| protocol | [internal/wire](internal/wire/README.md) |
| hauler: the sending side | [internal/hauler](internal/hauler/README.md) |
| customs: the read-back check | [internal/customs](internal/customs/README.md) |
| agent: the receiving side | [internal/agent](internal/agent/README.md) |
| streams | [internal/transport](internal/transport/README.md) |
| ledger | [internal/ledger](internal/ledger/README.md) |
| config | [internal/config](internal/config/README.md) |
| TUI | [internal/tui](internal/tui/README.md) |
| log file | [internal/logfile](internal/logfile/README.md) |
| plugin interface and protocol | [plugin](plugin/README.md) |
| audit: verify, import, housekeeping on the target | [internal/audit](internal/audit/README.md) |

## Licence

MPL-2.0. Plugins in their own packages may carry any licence.
