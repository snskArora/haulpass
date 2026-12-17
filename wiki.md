# haulpass wiki

The full design of v1. The section "What exists today" says how much of it is built.

## What exists today

Built and tested (2026-12-14), all from the command line:

| Area | State |
|---|---|
| `haulpass`, `haulpass tui` | the TUI: two panes (local, target), multi-select, new target folders, a queue of hauls, overall and per-file progress, conflict prompt, profile switcher, session-only settings, mouse. See [The TUI](#the-tui). |
| `haulpass agent install` (alias `upgrade`) | puts this binary on one or more targets over SSH and replaces an older copy; see [Agent](#agent) |
| Plugins | `after_haul` hook, compile-time plugins, run-time `.so` plugins; a Jellyfin library refresh exists as a `.so` in another repository. `haulpass plugin list`, `haulpass plugin build`. See [Plugins](#plugins). |
| `haulpass customs` (alias `verify`) | reads every ledger file back on the target and compares hashes; `--scan` adds files the ledger does not know; `--path` narrows it |
| `haulpass import` | stamps files that reached the target another way, each proven equal to its original |
| `haulpass housekeeping` | trash purge, stale part files, verify when due; `agent install --timer` schedules it on the target |
| `haulpass doctor` | connection, agent version, root, required paths, free space, ledger, last verify |
| `haulpass haul --repair` | the target reads back files it already has and replaces any that no longer match the original |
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

Not built yet: the plugins that run on the target (mergerfs, btrfs) and ledger formats, the path probe that sets the stream count, transfer receipts, metrics for node-exporter, the `ffprobe` check of sources, SSH key login, and agent builds for other platforms embedded in the release.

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
2. **Preflight.** The client sends the destination and the file list. The agent answers with required paths, free space, existing paths, ledger entries and leftover part files. Files the target does not have start travelling at once. Files its ledger already lists are compared in the background while the others travel: each original is read and hashed here, and it is skipped (same content), sent (the target lost its copy), or held back as a conflict (other content). A haul with a conflict still hauls everything else; the conflicts are listed at the end and nothing of theirs is touched on the target. Free space is checked for the first set before a byte moves, and for each later file as it joins; one that no longer fits is refused on its own.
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

The hash is chosen per profile and recorded with each entry. A file that is replaced gets a new ledger line appended, and the later line wins; the replaced lines are dropped in one pass when the haul ends (or by the next housekeeping, if it ended badly), so until then `sha256sum -c` would complain about them. A root has one ledger. When the settings name a hash whose ledger is not there but another ledger is, haulpass refuses to haul, verify or import and says so, so a changed `hash` cannot quietly start a second, empty ledger. [`haulpass ledger migrate`](#changing-the-hash) moves a ledger to another hash. Planned: a sidecar file with provenance (when a file was added, its size, how it was verified).

### Deduplication and overwrite

| Case | Behaviour |
|---|---|
| Same path, same hash | already there: skipped |
| Same path, different hash | conflict: that file is held back, the rest of the haul goes through. Overwrite can be enabled for one transfer and switches itself off afterwards. |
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
| `plugins`, `after_haul`, `[profile.<name>.plugin.<plugin>]` | plugins to run, a command to run after a haul, and each plugin's own settings |
| `verify_days`, `housekeeping` | scheduled verify (off unless set) and when the timer runs (systemd calendar time, default `daily`) |
| `trash_days` | retention of replaced files |
| `agent_path`, `known_hosts` | SSH details |

## Verify, scan, import, housekeeping, doctor

These run on the target, where the files are. For an SSH target the client starts the same haulpass there in local mode and reads its findings back, so only findings cross the network.

| Command | What it does |
|---|---|
| `haulpass customs` | for every file in the ledger: drop it from the page cache, read it back from the disk, hash, compare. Several files are read at a time: one worker per processor on the target, 16 at most, or `--jobs <n>`. The progress line and the closing summary show the read rate. Findings: `missing`, `mismatch`, `unreadable`. Exit status is non-zero when anything is found. Changes nothing. |
| `haulpass customs --scan` | also walks the library, several folders at a time, and reports `untracked`: files on the disk that the ledger does not list. The profile's [`scan` section](#the-scan-section) narrows the walk. |
| `haulpass import -d <folder> -s <originals>` | for files that arrived another way. Each original is hashed here; the copy at the matching path on the target is read back and hashed there; an equal copy gets its ledger line. Both sides work on several files at a time. A different or missing copy is refused. A file with no original cannot be imported. |
| `haulpass housekeeping` | deletes trash older than `trash_days`, deletes part files untouched for `--part-days` (default 7), and runs a whole-library verify when `verify_days` is set and the last one is older. Does nothing while a transfer holds the root. |
| `haulpass agent install --profile <name> --timer` | writes a systemd user service and timer on the target (`haulpass-<name>.timer`, no root needed) that run housekeeping on the `housekeeping` schedule. Without `loginctl enable-linger` on the target it only runs while that user is logged in; the command says so. |
| `haulpass doctor` | checks settings, SSH login, agent version, root, required paths, free space against `min_free`, the ledger and the last verify. |

### The scan section

```toml
[profile.lab.scan]                      # in a profile's own file: [scan]
docks = ["films", "shows"]
embargos = [".Trash-1000", "*.nfo", "shows/tmp"]
```

| Key | Meaning | Empty |
|---|---|---|
| `docks` | the only folders below the root that `customs --scan` walks for untracked files | the whole root is walked |
| `embargos` | files and folders left out of the walk. An entry with a `/` is a path below the root; one without is a file or folder name at any depth. Both may use `*` and `?`. An embargoed folder is not entered. | nothing is left out |

An embargo wins over a dock. `--path` overrides the docks for one run; the embargos still apply. `--scan-docks` and `--scan-embargos` replace the profile's lists for one run; on the command line the items are separated by commas, and a comma inside a name is written `\,`. Only the walk for untracked files is narrowed: the ledger check, `import` and `ledger migrate` are not.

### Changing the hash

```bash
haulpass ledger migrate --new-hash xxh3-128      # the profile still names the old hash
```

It runs on the target and reads every stamped file once, hashing it with the old and the new hash in the same pass. A file enters the new ledger only when its old hash still matches.

| Point | Behaviour |
|---|---|
| A file that is missing, unreadable or no longer matches | reported and left out of the new ledger; the rest is migrated and the command exits non-zero. Haul the original again with `--overwrite` afterwards to stamp it. |
| Where it runs | on an SSH target, as a job of its own on the target. The command starts it and follows its progress. A dropped connection or a stopped command does not stop the job. |
| Following and stopping | the same command again follows a running job, or shows how a finished one went. `--stop` stops it, also in the middle of a large file; what it finished is kept. |
| Hauls meanwhile | refused, with a message that names the migration: it holds the root's lock. The lock is held by the job's process, so it is released the moment the job ends, however it ends. It refuses to start while a haul is running. |
| Stopped or crashed | start it again; entries already in the new ledger are not read again. New entries are saved every 2 seconds. A file that a haul replaced between the two runs is read again, and an entry the old ledger no longer has is dropped. |
| Files left out | also listed in `.haulpass/migrate-left-out.<new hash>.txt` in the root, written anew by every run. |
| The old ledger | moved to `.haulpass/manifest.<old hash>.<date>` in the root when every entry was looked at. Nothing is deleted. |
| Afterwards | set `hash` in the profile to the new one; the command prints the line. Until then haulpass refuses the root. |
| Time | one read of every stamped file. Files are read and hashed several at a time: one worker per processor on the target, 16 at most, or `--jobs <n>`. It also counts as a whole-library verify. |

A damaged or missing file is repaired with `haulpass haul --repair -d <folder> -s <originals>`: the target reads back every file it already has, and any that no longer matches its original is replaced (the damaged copy goes to the trash). A plain rerun does not do this: it trusts the ledger and skips what is listed there. The sources that the target already lists are read and hashed here, so a file is only skipped when its content is proven equal. This can take long when much of the selection is already on the target, so it runs while the other files are sent: a note says how many files and bytes are read, and a `comparing with the target` line shows files, bytes and rate. Several files are read at a time, but only one when the sources are on a spinning disk, where parallel reads slow each other down. Cancelling stops it at once. For a repair the target reads its copies back over all streams at once.

## The TUI

`haulpass` with no arguments, or `haulpass tui`, opens it with the default profile; `--profile`, or `--to` and `--root`, choose another target.

| Part | What it does |
|---|---|
| Left pane | local files. `space` selects files and folders, `a` all or none, `.` shows dot files. The selection survives moving between folders. |
| Right pane | the target below the root, read over a read-only stream that takes no lock. `+` marks a file stamped in the ledger, `?` one on the target that the ledger does not know. `n` names a new folder; it is created by the first haul into it. |
| `c` or `F5` | queues the selection into the folder open on the right. Everything selected travels as one haul, so plugins run once for it. A selected file lands in the open folder; a selected folder lands there as a folder of the same name, as a file manager would copy it. |
| Queue | hauls run one after another; more can be added while one runs. `x` cancels the running one and keeps what reached the target. |
| Bottom panel | the overall bar by bytes with `(x/y files) (a/b size)`, rate and ETA, up to three files in flight with their phase (hauling or customs), and the log. Long log lines wrap; `[` and `]` or the mouse wheel over the panel scroll it back and forward. The panel is 14 rows high on a terminal of 34 rows or more, 10 below that. Every log line also goes to the [log file](#the-log-file). |
| Conflict | when a haul ends with files held back, a prompt lists them. `y` sends just those files again with overwrite enabled, for that one haul; `n` leaves them. |
| `p` | switches profile (not while a haul runs). |
| `e` | settings for this session: every config key can be changed, checked before it is accepted, and forgotten when haulpass exits. The config file is not touched. |
| Password | asked once per target on connecting, kept in memory until haulpass exits, never written. The headless `haul` keeps it for one run only. |
| Mouse | click focuses a pane and picks a row; the wheel scrolls the pane or the log under it. `m` releases the mouse to the terminal so text can be selected and copied the usual way; `m` again takes it back. (Most terminals also select with Shift held while dragging, without `m`.) |

Keys: `tab` switches pane, arrows or `hjkl` move, `enter` opens, `backspace` goes up, `r` rereads, `?` shows help, `q` quits.

## Plugins

Extension goes through the Go interfaces in the public [`plugin`](plugin/README.md) package.

| Kind | How | Platforms | State |
|---|---|---|---|
| Hook | `after_haul = "<command>"` in a profile, or `--after-haul`. No code. | all | built |
| Compile-time | a Go package that registers itself by name and is linked into haulpass | all | built (`hook` is one) |
| Run-time | a `.so` named by absolute path in the profile's `plugins` list | Linux and macOS, plugin flavour of the release | built |
| On the target | filesystem plugins: mergerfs, btrfs | - | not built |
| Ledger formats | other ledger layouts | - | not built |

A profile lists what it uses and gives each plugin its own section:

```toml
[profile.lab]
to = "msi@10.10.1.10"
root = "/srv/media/pool"
plugins = ["/home/sunny/.local/lib/haulpass/jellyfin.so"]
after_haul = "notify-send 'haulpass' \"$HAULPASS_STAMPED files stamped\""

[profile.lab.plugin.jellyfin]
url = "http://10.10.1.10:8096"
```

Plugins are loaded and configured before anything is sent, so a wrong name or setting stops the run early. After the haul each one is told what was stamped. A plugin that fails then is a warning, not an error: the files are stamped already.

### Hook

Runs one command with `sh -c` on the machine haulpass runs on, only when the haul stamped at least one file. The stamped paths arrive on its stdin, one per line. The haul is described by `HAULPASS_PROFILE`, `HAULPASS_TARGET`, `HAULPASS_ROOT`, `HAULPASS_DEST`, `HAULPASS_STAMPED` (a count) and `HAULPASS_BYTES`. The command runs with your rights; treat a profile file like a script.

### Run-time plugins

A run-time plugin is a Go `package main` that exports `func New() plugin.Plugin`. It lives in its own repository, not here. The author's own (Jellyfin library refresh, and later mergerfs and btrfs) are in [snskArora/tools](https://github.com/snskArora/tools) under `haulpass-plugins/`, each with its settings documented there.

```bash
go build -o haulpass ./cmd/haulpass            # in the haulpass tree; needs a C compiler, so the binary can load plugins
cd <the plugin's module>
haulpass plugin build ./jellyfin -o ~/.local/lib/haulpass/jellyfin.so
haulpass plugin list                           # says whether this binary can load .so files
```

The `.so` and the haulpass that loads it must be built against the same haulpass source, with the same Go version and build flags; Go refuses anything else. So the plugin's `go.mod` must resolve `github.com/snskArora/haulpass` to the tree the binary came from. A plugin needs rebuilding only when the code of the `plugin` package, the Go version or the build flags change; changes elsewhere in haulpass leave an existing `.so` loadable. The release has a `linux-amd64-plugins` archive with a haulpass that can load plugins. The static binaries for other platforms cannot load `.so` files.

In the TUI the plugins of the starting profile are set up before the screen opens, so the key prompt appears in the terminal first. A profile switched to later that needs to ask is reported in the log with what to do.

### Planned: mergerfs and btrfs

Both would run on the target, beside the agent, and live with the other plugins in [snskArora/tools](https://github.com/snskArora/tools), not in this repository. The transfer itself uses plain POSIX calls and works on any filesystem; these add what only the filesystem knows.

| Plugin | What it would add |
|---|---|
| mergerfs | pool awareness: check that every branch is mounted before a haul (what `require_paths` with marker files does by hand today), show free space per branch and not only for the pool, say which disk a file landed on, and keep trash on the same branch so replacing a file is a rename and not a copy |
| btrfs | disk health in `doctor` and housekeeping: device error counters and the state and age of the last scrub, so a failing disk is noticed before a verify finds damaged files |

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

## The log file

What haulpass tells you is also appended to a plain text file, one line each, with the time and the command:

```
2026-12-17 02:45:26  haul  started: haulpass haul -d mvs/eng -s /home/me/film
2026-12-17 02:51:02  haul  3 stamped, 0 skipped, 0 failed, 4.1 GiB in 5m36s over 5 streams
```

| Point | Behaviour |
|---|---|
| Where | `~/.local/state/haulpass/haulpass.log` (`$XDG_STATE_HOME/haulpass/` when that is set; the user cache folder on macOS and Windows). `HAULPASS_LOG=<path>` moves it, `HAULPASS_LOG=off` turns it off. |
| What | the log panel of the TUI, and what `haul`, `customs`, `import`, `housekeeping` and `ledger migrate` print, errors included. A progress bar is not logged, only the lines that stay. |
| What not | output asked for with `--json`, and anything haulpass runs on a target for a client: the client keeps the record. Passwords and keys never reach it; the command line does. |
| Size | at most 70000 lines. When it is full the oldest tenth is dropped. |
| Several haulpass at once | they share the file; each write is locked. |

Follow it live with `tail -f ~/.local/state/haulpass/haulpass.log`.

## Other commands

| Command | What |
|---|---|
| `haulpass doctor` | checks a target: agent version, disks, free space, SSH connection limits |
| headless mode | the same engine with machine-readable events and exit codes |
| receipts | a log on both ends of what was sent, when, and how it was verified |

## Roadmap

See the v1 and v2 tables in the [README](README.md).
