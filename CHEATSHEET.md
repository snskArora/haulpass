# haulpass cheatsheet

`root` is the top of the library on the target. `dest` (`-d`) is a folder below it. `src` (`-s`) is what you send. A file lands at `root/dest/<path inside src>`.

## First time

| Do | Command |
|---|---|
| Build | `go build -o haulpass ./cmd/haulpass` |
| Put haulpass on the target | `haulpass agent install --to user@host` |
| Create a profile (asks questions) | `haulpass config create lab --default` |
| Check the target is ready | `haulpass doctor` |

## Every day

| Do | Command |
|---|---|
| Open the full-screen interface | `haulpass` |
| Send a folder's contents | `haulpass haul -d videos/trip -s ~/trip` |
| Send several sources into one folder | `haulpass haul -d videos/trip -s ~/a -s ~/b -s ~/clip.mkv` |
| See what would happen, send nothing | `haulpass haul -d videos/trip -s ~/trip --dry-run` |
| Replace changed files, this run only | `haulpass haul -d videos/trip -s ~/trip --overwrite` |
| Resume after Ctrl-C or a dropped link | run the same command again |
| Use another profile | `haulpass haul --profile nas -d docs -s ~/docs` |
| No profile at all | `haulpass haul --to user@host --root /srv/library -d docs -s ~/docs` |
| Same machine | `haulpass haul --to local --root /mnt/disk -d docs -s ~/docs` |

## In the interface

| Key | Does |
|---|---|
| `tab` | switch between local (left) and target (right) |
| arrows, `hjkl`, `pgup`, `pgdn` | move |
| `enter` / `backspace` | open folder / go up |
| `space`, `a`, `esc` | select, select all or none, clear the selection |
| `n` | name a new folder on the target |
| `c` or `F5` | haul the selection into the folder open on the right |
| `x` | cancel the running haul (what arrived is kept) |
| `p` / `e` | switch profile / settings for this session only |
| `[` / `]` | scroll the log back / forward (also the mouse wheel over it) |
| `m` | release the mouse to select and copy text; `m` again takes it back |
| `y` / `n` | when a haul ends with files held back: replace them / leave them |
| `r`, `.`, `?`, `q` | reread, show dot files, help, quit |

On the target side `+` is a stamped file and `?` is a file the ledger does not know.

## Checking and repairing

| Do | Command |
|---|---|
| Verify every file against the ledger | `haulpass customs` |
| Verify one folder | `haulpass customs --path videos/trip` |
| Also list files the ledger does not know | `haulpass customs --scan` |
| Adopt files copied another way, proven against the originals | `haulpass import -d videos/trip -s ~/trip` |
| Fix damaged or missing files | `haulpass haul --repair -d videos/trip -s ~/trip` |
| Check the ledger by hand, on the target (sha256 profiles) | `cd <root> && sha256sum -c --quiet .manifest.sha256` |

## Keeping the target tidy

| Do | Command |
|---|---|
| Purge old trash and abandoned part files now | `haulpass housekeeping` |
| Move the ledger to another hash | `haulpass ledger migrate --new-hash xxh3-128`, then set `hash` in the profile |
| Read what haulpass said earlier | `less ~/.local/state/haulpass/haulpass.log` (last 70000 lines; `tail -f` follows it) |
| Copy text out of the TUI | press `m`, select with the mouse, press `m` again |
| Let the target do it on a schedule | `haulpass agent install --profile lab --timer` |
| Upgrade haulpass on the target | `haulpass agent upgrade` |
| Follow or stop a running ledger migration | the same `ledger migrate` command again / with `--stop` |

## Plugins

| Do | Command or setting |
|---|---|
| Run a command after each haul | `after_haul = "..."` in the profile, or `--after-haul "..."` |
| Build a run-time plugin, for a haulpass you built yourself | in the plugin's own source folder: `haulpass plugin build ./jellyfin -o ~/.local/lib/haulpass/jellyfin.so` |
| Build one for the release's `linux-amd64-plugins` archive | inside a haulpass checkout at the release's tag, with the plugin's folder copied in: `CGO_ENABLED=1 go build -buildmode=plugin -trimpath -o ~/.local/lib/haulpass/jellyfin.so ./jellyfin`, with the Go version `go version ./haulpass` prints. See the wiki, "Run-time plugins". |
| Use it | `plugins = ["/home/<you>/.local/lib/haulpass/jellyfin.so"]` and a `[profile.<name>.plugin.jellyfin]` section with `url` |
| Give the API key without being asked | `HAULPASS_JELLYFIN_API_KEY=... haulpass haul ...` |
| What this binary supports | `haulpass plugin list` |

## Profiles

| Do | Command |
|---|---|
| Where the config file is | `haulpass config path` |
| List profiles | `haulpass config list` |
| Show a profile's effective settings | `haulpass config show lab` |
| Change a profile (same questions, current values shown) | `haulpass config update lab` |
| Make a profile the default | `haulpass config use lab` |
| A commented template | `haulpass config example` |

## Settings worth knowing

Every config key is also a flag (`streams` is `--streams`) that overrides the profile for one run.

| Key | Default | What |
|---|---|---|
| `streams` | 4 | parallel connections |
| `hash` | sha256 | ledger hash: `sha256`, `xxh3-128` or `blake3` |
| `compression` | auto | `auto`, `on` or `off` |
| `no_compress` | built-in list | file types never test-compressed; `none` tests all |
| `limit` | none | bandwidth cap per second, for example `20MiB` |
| `min_free` | 0 | space that must stay free on the filesystem the files land on |
| `require_paths` | none | paths that must exist on the target, for example pool branch markers |
| `trash_days` | 5 | how long a replaced file stays in the trash |
| `[scan]` `docks` | whole root | the only folders `customs --scan` walks for untracked files |
| `[scan]` `embargos` | none | files and folders the scan leaves out: paths below the root, or names with `*` and `?` |
| `verify_days` | off | housekeeping verifies the library when the last check is older |

## Reading the output

| Line | Means |
|---|---|
| `stamped` | sent, read back from the target's disk, hash equal, written to the ledger |
| `skipped` | already on the target with the same content |
| `failed` | not stamped; the reason follows |
| `note  resumed` | chunks from an earlier run were kept |
| `comparing with the target` | originals the target already lists are being read to prove them equal; the other files travel meanwhile |
| `held back, the target already has` | same path, other content: those files were not sent, everything else was; use `--overwrite` if you mean it |
| `not enough space on the target` | the filesystem the files would land on is too full. The line names the folder it was measured at: the destination, or the deepest folder above it that exists |
| `compression: X sent as Y` | what compression saved on the wire |

## Sources on another machine

haulpass sends from the machine it runs on. For sources on a remote machine, run it there (`agent install` already put it at `~/.local/bin/haulpass`).

| Do | Command |
|---|---|
| Between two folders or disks of the same remote machine | `ssh -t user@A '~/.local/bin/haulpass haul --to local --root /srv/library -d docs -s /mnt/usb/docs'` |
| From remote machine A to remote machine B | `ssh -t user@A '~/.local/bin/haulpass haul --to user@B --root /srv/library -d docs -s /data/docs'` |

Full documentation: [wiki.md](wiki.md).
