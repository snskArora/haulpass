# haulpass wiki

The full design of v1. The section "What exists today" says how much of it is built.

## What exists today

Built and tested (2026-12-14), all from the command line:

| Area | State |
|---|---|
| `haulpass`, `haulpass tui` | the TUI: two panes (local, target), multi-select, new target folders, a queue of hauls, overall and per-file progress, conflict prompt, profile switcher, session-only settings, mouse. See [The TUI](#the-tui). |
| `haulpass agent install` (alias `upgrade`) | puts this binary on one or more targets over SSH and replaces an older copy; see [Agent](#agent) |
| `haulpass customs` (alias `verify`) | reads every ledger file back on the target and compares hashes; `--scan` adds files the ledger does not know; `--path` narrows it |
| `haulpass import` | stamps files that reached the target another way, each proven equal to its original |
| `haulpass housekeeping` | trash purge, stale part files, verify when due; `agent install --timer` schedules it on the target |
| `haulpass doctor` | connection, agent version, root, required paths, free space, ledger, last verify |
| `haulpass haul` (alias `send`) | plan, preflight (required paths, free space, conflicts, case collisions), parallel streams, chunked files, one read of the source, customs (read-back from disk after dropping the page cache), stamp |
| Hashes | sha256, xxh3-128, BLAKE3, each checked against its reference answer |
| Targets | SSH with a password asked once, or `local` for a folder on the same machine |
| Compression | zstd in memory, `auto`, `on` or `off`; large files tested chunk by chunk; `auto` moves the effort by measured throughput |
| Small files | batched into one frame, one ledger write per batch |
| Recovery | a chunk damaged in transit is resent; a dropped or stalled connection is replaced; a file that fails customs is sent again once and never stamped if it fails twice |
| Resume | an interrupted transfer leaves part files; the next run keeps every chunk that is already right |
| Interrupted stamp | the ledger line is written before the file is renamed into place, so a file the ledger lists but the target lacks is completed or restored by the next run |
| Overwrite | refused unless `--overwrite` is given for that run; the old copy goes to the trash (default 5 days), purged when a transfer starts |
| Config | one TOML file with a base and profiles, standalone profile files, `config create/update/list/show/use/example/path` |
| Output | a progress bar over the whole haul by bytes with `(x/y files) (a/b size)`, rate and ETA; a closing line with bytes sent, bytes on the wire and the compression effort; `--dry-run`; `--json` with a closing summary line |
| Locking | one transfer per root at a time |

Not built yet: plugins and hooks (mergerfs, Jellyfin, btrfs, ledger formats), the path probe that sets the stream count, transfer receipts, metrics for node-exporter, the `ffprobe` check of sources, SSH key login, and agent builds for other platforms embedded in the release.

Known limits of what exists:

- The binary has to be copied to the target by hand.
- Part files of a transfer that is never retried stay on the target until housekeeping exists.
- Not yet run against a real OpenSSH server or a mergerfs pool; the SSH path is tested against an SSH server inside the tests.
- A login script on the target that prints text for non-interactive logins breaks the protocol; haulpass says so when it happens.

## Terms

| Term | Meaning |
|---|---|
| Client | haulpass on the workstation: the TUI or headless mode. It coordinates every transfer. |
| Agent | the same program on a target, started over SSH as `haulpass agent`. It exits when the connection closes. |
| Target | a host plus a root folder that files are sent into. |
| Profile | a named set of configs: targets, limits, hash, compression, plugins, hooks. |
| Hauler | the part of the client that ships files to the target. |
| Customs | the check on the target: a file is read back from disk and compared with the hash the sender declared. |
| Customs officer | a worker doing those checks. |
| Stamp | the ledger entry a file gets once it passes customs. No pass, no stamp. |
| Ledger | the target's record of every stamped file and its hash. |
| Plugin | Go code implementing one of haulpass's interfaces. |
| Hook | a command or HTTP call declared in config, run at a lifecycle point. |

## Architecture

One engine, several front ends. The TUI and headless mode call the same engine; a browser GUI is planned for v2 on the same base.

The client opens SSH connections with Go's SSH library. Password and passphrase-protected key logins are supported; the secret is asked once, kept in memory, reused for every connection of the session and never written to disk. Host keys are checked against `known_hosts`.

There is no daemon and no listening port. Authentication and encryption are SSH's.

Endpoints are symmetric in the engine: any endpoint, local or agent, can send and receive. v1 only exposes workstation -> target; pull and multi-target in v2 need no protocol change.

## Protocol

The protocol assumes only a set of reliable byte streams, so the transport can be swapped. v1 uses one SSH connection per stream; QUIC is planned as an option in v2.

Why several TCP connections and not one: a lost packet stalls only the chunk on its own connection while the others keep flowing.

Every frame has three parts:

| Part | Content |
|---|---|
| Envelope | fixed binary: frame type, header length, payload length |
| Header | a protobuf message (control data, or a chunk's file id, offset, checksum and flags) |
| Payload | optional raw bytes, used only by chunks and batches |

### A transfer, step by step

1. **Connect.** One SSH connection starts the agent and takes the root's lock. Both sides exchange protocol and program versions.
2. **Preflight.** The client sends the destination and the file list. The agent answers with required paths, free space, existing paths, ledger entries and leftover part files. Refusals and conflicts are shown before a byte moves.
3. **Data connections.** More SSH connections are opened, up to `streams`. (The path probe that will pick the count is not built yet.)
4. **Chunks.** Large files are cut into chunks and written at their offsets into a hidden `.part` file beside the destination. Each chunk frame names its file and offset, so any connection can carry any chunk. When a part file is left from an earlier run, the client first asks whether a chunk is already there and right.
5. **Batches.** Small files travel many to a frame.
6. **One read.** The client reads each source file once, computing the whole-file hash as chunks leave.
7. **Customs.** The agent syncs the file to disk, drops it from the page cache, reads it back and compares the hash. On a mismatch the file is sent again once.
8. **Stamp.** The ledger line is written and synced, then the file is renamed into place without replacing anything.
9. **Goodbye.** The client tells the agent it is done, which releases the lock at once.

An idle connection is probed every 15 seconds; one that does not answer is closed and replaced. Ctrl-C closes every connection immediately and leaves the part files for the next run.

## Compression

zstd, always in memory. No temporary file is created on the source or the target; what is being received sits in a hidden part file beside its destination, which is also what a later run resumes from.

| Case | Behaviour |
|---|---|
| Small files (under `batch_below`, default 5 MiB) | packed in memory into a batch, compressed as one unit, sent as one frame. One round trip per batch; each file keeps its own hash, read-back check and ledger entry. |
| Large files (from `compress_above`, default 64 MiB) | the first chunk is test-compressed, with a re-test every 32 chunks. Chunks are compressed independently; one that saves less than 2% travels raw. |
| Files in between | travel uncompressed. |
| Compressed file types (`no_compress`) | never tested and always sent raw: video, audio, images, archives, office files and packages by extension (`mkv`, `mp4`, `jpg`, `zip`, `pdf` and so on). The key replaces the built-in list; `none` tests every type. A batch made only of such files is not tested either. |
| `auto` | the effort moves while the transfer runs: up when chunks wait for a free connection and at least half of them shrank, down (as far as "off") when connections wait for the compressor. A move that costs more than a tenth of throughput is undone. |

The pure-Go zstd has four effort tiers, roughly zstd 1, 3, 7 and 11; numeric levels map onto them, so `level_min` and `level_max` select a range of tiers.

Modes: `auto`, `on`, `off`. Transfer buffers are capped at 1 GiB by default (`memory`).

## Integrity and the ledger

| Hash | Use |
|---|---|
| sha256 (default) | computable on any device; matches `sha256sum` manifests |
| xxh3-128 | fastest; detects accidental damage, not deliberate tampering |
| BLAKE3 | fast and cryptographic |

The hash is chosen per profile and recorded with each entry. A sidecar file beside the ledger records provenance: when a file was added, its size, and how it was verified. `haulpass ledger migrate` moves a ledger to another hash by checking each file against its old hash first.

### Deduplication and overwrite

| Case | Behaviour |
|---|---|
| Same path, same hash | already there: skipped |
| Same path, different hash | conflict: refused. Overwrite can be enabled for that one transfer and switches itself off afterwards. |
| Same hash, different path | a warning, then copied |

An overwritten file moves to `<root>/.haulpass/trash/`. Retention is `trash_days` (default 5; 0 deletes at once). Trash older than that is purged when a transfer starts, and later by the housekeeping timer. Where a pool refuses the rename into the trash folder, the old copy stays beside the file under a hidden name and is purged the same way.

### Files added another way

An on-demand scan (never automatic) lists untracked files (on disk, not in the ledger) and missing files (in the ledger, gone from disk).

Importing an untracked file runs automatic checks: readable end to end, owner and modes, legal name, non-zero size, not still being written, duplicates, and optionally `ffprobe`. It then requires proof against the original, by content only (name and path need not match):

- the original picked on the workstation, hashed and compared by haulpass, or
- "original on another device?", which shows how to compute the hash there and takes the result.

A file with no original cannot be imported and stays listed as untracked.

### verify

`haulpass verify` checks every file against the ledger, with one worker per disk where a plugin can tell which disk holds a file. It runs on demand. Scheduled verify is off by default; a profile can enable it with its own period. It writes metrics for node-exporter's textfile collector.

## Config

One TOML file holds everything (`haulpass config path` prints where; `--config` or `HAULPASS_CONFIG` override it):

- at the top, `default` and the `profiles` list
- a `[base]` section inherited by every profile
- one `[profile.<name>]` section per profile

A profile's settings are written in its section, or in a standalone file named by `file` (an absolute path), or both. The order is base, then the section, then the file: the file wins.

| Command | What |
|---|---|
| `haulpass config create <name>` | asks for every setting, writes a new standalone file and adds the reference. `--file <path>` chooses where; an existing file is checked and referenced as it is. `--inline` writes into the config file itself. `--default` makes it the default. |
| `haulpass config update <name>` | the same questions, starting from the current values |
| `haulpass config list` | profiles, the default, where each lives, and whether it is usable |
| `haulpass config show <name>` | the effective settings |
| `haulpass config use <name>` | set the default profile |
| `haulpass config example` | prints a commented template |

Adding a reference or changing the default edits only that line, so comments in the config file survive. `--inline` and updates of an inline profile rewrite the file and lose them. Every change is checked before it is written; a change that would leave the config invalid is refused.

`haul` uses the profile named by `--profile`, or the default profile when `--to` is not given. Every setting is also a flag (`--streams`, `--hash`, `--trash-days`, ...) that overrides the profile for that run only.

| Key | Meaning |
|---|---|
| `to` | `user@host[:port]`, or `local` |
| `root` | absolute root folder on the target |
| `dest` | folder below the root that the sources are copied into (`-d`). A source file lands in it under its own name; a source folder (`-s`, repeatable) is copied recursively and its contents land in it, without the folder's own name. Two sources landing on the same path are refused before anything is sent. |
| `hash`, `ledger` | ledger hash and file name |
| `streams`, `chunk_size`, `memory` | parallel connections, chunk size, buffer cap |
| `min_free`, `require_paths` | preflight checks |
| `compression`, `level`, `level_min`, `level_max`, `batch_below`, `compress_above`, `no_compress` | compression |
| `limit` | bandwidth cap per second over all streams, for example `20MiB` |
| `verify_days`, `housekeeping` | scheduled verify (off unless set) and when the timer runs (systemd calendar time, default `daily`) |
| `trash_days` | retention of replaced files |
| `agent_path`, `known_hosts` | SSH details |

## Verify, scan, import, housekeeping, doctor

These run on the target, where the files are. For an SSH target the client starts the same haulpass there in local mode and reads its findings back, so only findings cross the network.

| Command | What it does |
|---|---|
| `haulpass customs` | for every file in the ledger: drop it from the page cache, read it back from the disk, hash, compare. Findings: `missing`, `mismatch`, `unreadable`. Exit status is non-zero when anything is found. Changes nothing. |
| `haulpass customs --scan` | also walks the library and reports `untracked`: files on the disk that the ledger does not list. |
| `haulpass import -d <folder> -s <originals>` | for files that arrived another way. Each original is hashed here; the copy at the matching path on the target is read back and hashed there; an equal copy gets its ledger line. A different or missing copy is refused. A file with no original cannot be imported. |
| `haulpass housekeeping` | deletes trash older than `trash_days`, deletes part files untouched for `--part-days` (default 7), and runs a whole-library verify when `verify_days` is set and the last one is older. Does nothing while a transfer holds the root. |
| `haulpass agent install --profile <name> --timer` | writes a systemd user service and timer on the target (`haulpass-<name>.timer`, no root needed) that run housekeeping on the `housekeeping` schedule. Without `loginctl enable-linger` on the target it only runs while that user is logged in; the command says so. |
| `haulpass doctor` | checks settings, SSH login, agent version, root, required paths, free space against `min_free`, the ledger and the last verify. |

A damaged or missing file is repaired by hauling its original again with `--overwrite`.

## The TUI

`haulpass` with no arguments, or `haulpass tui`, opens it with the default profile; `--profile`, or `--to` and `--root`, choose another target.

| Part | What it does |
|---|---|
| Left pane | local files. `space` selects files and folders, `a` all or none, `.` shows dot files. The selection survives moving between folders. |
| Right pane | the target below the root, read over a read-only stream that takes no lock. `+` marks a file stamped in the ledger, `?` one on the target that the ledger does not know. `n` names a new folder; it is created by the first haul into it. |
| `c` or `F5` | queues the selection into the folder open on the right. The selected files travel as one haul. Each selected folder is a haul of its own into a folder of the same name, as a file manager would copy it. |
| Queue | hauls run one after another; more can be added while one runs. `x` cancels the running one and keeps what reached the target. |
| Bottom panel | the overall bar by bytes with `(x/y files) (a/b size)`, rate and ETA, up to three files in flight with their phase (hauling or customs), and the log. |
| Conflict | a refused haul opens a prompt listing the files. `y` enables overwrite for that one haul; the next haul is refused again. |
| `p` | switches profile (not while a haul runs). |
| `e` | settings for this session: every config key can be changed, checked before it is accepted, and forgotten when haulpass exits. The config file is not touched. |
| Password | asked once per target on connecting, kept in memory until haulpass exits, never written. The headless `haul` keeps it for one run only. |
| Mouse | click focuses a pane and picks a row; the wheel scrolls. |

Keys: `tab` switches pane, arrows or `hjkl` move, `enter` opens, `backspace` goes up, `r` rereads, `?` shows help, `q` quits.

## Plugins

All extension goes through Go interfaces defined in this repo. Extension points: filesystem driver, preflight checks, lifecycle events, ledger format, transport, import verification.

| Kind | How | Platforms |
|---|---|---|
| In-tree | ships with haulpass: mergerfs, Jellyfin, btrfs, ledger formats | all |
| Compile-time | a Go package that registers itself by name; `haulpass build --with <package>` produces a custom binary including its agents | all |
| Run-time | a `.so` built with Go's `plugin` package and named in config | Linux, macOS |
| Hook | a command or HTTP call in config, no code | all |

The transfer path itself uses plain POSIX calls and works on any filesystem. Filesystem plugins add extras such as error counters, scrub status and pool awareness.

A plugin that runs on the agent executes on the target as your user, so it is installed only after confirmation.

## Agent

The agent is the same binary, started over SSH as `haulpass agent`. It installs into the home folder, without root.

Planned and not built yet: each release binary embeds the Linux agent builds, so client and agent always match on any client platform; and during install it offers to add a systemd user timer (no root) for housekeeping: trash purge and other expiry work, daily by default, schedule set in config. Housekeeping also starts a scheduled verify when a profile has enabled one and it is due.

### Install and upgrade

`haulpass agent install` and `haulpass agent upgrade` are the same command: it installs where nothing is there and replaces what differs.

| Step | What happens |
|---|---|
| Targets | every `--profile` and `--to` given, both repeatable; with neither, the default profile. A `local` target is skipped. |
| Platform | `uname -sm` on the target must match this binary. For another OS or CPU, build for it and pass `--binary <file>`. |
| Compare | the sha256 of the copy on the target; the same binary is left alone ("already up to date"). |
| Upload | to a temporary name beside the destination, mode 755. |
| Check | the upload's sha256 must match, and it must run (`--version`) on the target. |
| Replace | one rename over the old copy. A failed check removes the upload and leaves the target as it was. |

The destination is the profile's `agent_path`, or `--agent-path` for `--to` targets, by default `.local/bin/haulpass` below the home folder. Each target asks for its password once. Not built yet: binaries for other platforms embedded in the release, and the optional systemd user timer for housekeeping.

## Ground rules

- The agent refuses any path outside the profile root, including through symlinks.
- File names are normalised to one Unicode form; names differing only by case are refused.
- Regular files only. Modification times are preserved. Symlinks and special files are skipped with a warning.
- One lock per root: two clients cannot write the same target at once.

## Other commands

| Command | What |
|---|---|
| `haulpass doctor` | checks a target: agent version, disks, free space, SSH connection limits |
| headless mode | the same engine with machine-readable events and exit codes |
| receipts | a log on both ends of what was sent, when, and how it was verified |

## Roadmap

See the v1 and v2 tables in the [README](README.md).
