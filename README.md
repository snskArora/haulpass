# haulpass

File sync with a customs desk. Haul -> verify -> record. No pass, no stamp.

Verified file transfer to servers you own, with a terminal UI: files are hauled to the target, read back from its disk at customs, and only those that pass are stamped into the ledger.

**Status: early.** Hauling, the TUI, verify, import, housekeeping, doctor and agent install work. Plugins work (a built-in hook, and run-time `.so` plugins kept in their own repositories); the target-side plugins and a few extras from the v1 list are not built yet. [CHEATSHEET.md](CHEATSHEET.md) has the commands on one page. [wiki.md](wiki.md) has the full design and says what exists.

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
| Transfer | parallel SSH connections (password or key), chunked large files, resume per chunk, auto-reconnect, bandwidth limit, path probe that sets the stream count |
| Integrity | one read of the source, read-back verify on the target after dropping the page cache, write-once ledger, choice of sha256 (default), xxh3-128 or BLAKE3 per profile |
| Compression | zstd, in memory only (no temporary files), tested per large file, small files batched and compressed together, automatic off on fast links |
| Safety | conflicts refused, one-shot overwrite switch, trash with retention (default 5 days), warning when the same content already exists elsewhere |
| TUI | multi-select file picker, remote browser, queue, dry run, live progress, profile switcher, session-only setting changes |
| Files added another way | on-demand scan for untracked and missing files, import after proof against the original |
| `verify` | checks every file against the ledger, on demand; a schedule can be enabled per profile |
| Agent | embedded in the client, installed over SSH to one or many targets, optional systemd user timer for housekeeping (trash purge, scheduled verify when enabled) |
| Config | one file, several profiles over a shared base, interactive `config create` and `config update` |
| Plugins | built-in hook, compile-time Go packages, run-time `.so` on Linux and macOS, plus declarative hooks |
| Extras | `doctor`, headless mode with machine-readable events, transfer receipts, metrics for node-exporter, optional `ffprobe` check of sources |
| Releases | Linux, macOS and Windows binaries |

## v2

| Area | What |
|---|---|
| One-to-many | read and hash once, send to several targets, each verifying on its own |
| Many-to-one and pull | sources on several different machines hauled into one target in a single run; fetch with verification against the ledger |
| QUIC | optional transport for long, lossy links |
| Browser GUI | a second front end on the same engine |
| Branch steering | write to several disks of a pool at once (may be dropped after measuring) |
| Remote to remote | source and target are two different machines, neither of them the one haulpass runs on; the data travels directly between them |

## Build and try

```bash
go build -o haulpass ./cmd/haulpass
./haulpass haul --to local --root /srv/library -d "videos/trip" -s ~/trip
./haulpass haul --to user@host --root /srv/library -d "videos/trip" -s ~/trip
```

`--to local` targets a folder on the same machine. A remote target needs haulpass on it too: `./haulpass agent install --to user@host` puts it at `~/.local/bin/haulpass` and later upgrades it.

With a profile, the settings live in the config file:

```bash
./haulpass config create library   # asks for target, root, hash and the rest
./haulpass haul -s ~/trip          # uses the default profile, its dest included
./haulpass haul --profile library -d "videos/other" -s ~/trip
```

| Command | What |
|---|---|
| `haulpass` or `haulpass tui` | the full-screen interface: local files left, target right, queue below. `?` lists the keys |
| `haul` | send, check at customs, stamp. `--dry-run`, `--overwrite`, `--repair`, `--json` |
| `agent install` (alias `upgrade`) | copy this binary to one or more targets, checked before it replaces the old one |
| `customs` (alias `verify`) | check the target's files against the ledger; `--scan` lists files the ledger does not know |
| `import` | stamp files copied another way, after proof against the originals |
| `housekeeping` | purge old trash and abandoned part files; verify when due |
| `doctor` | check that a target is ready |
| `plugin list`, `plugin build` | what is built in, and build a run-time plugin |
| `ledger migrate` | move the ledger to another hash, checking every file against its old hash first |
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
| plugin interface | [plugin](plugin/README.md) |
| audit: verify, import, housekeeping on the target | [internal/audit](internal/audit/README.md) |

## Licence

MPL-2.0. Plugins in their own packages may carry any licence.
