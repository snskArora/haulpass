# audit

Work done on a library where it lives, on the target itself: `Verify` (and scan), `Adopt` (the target's half of import), `Tidy` (housekeeping), `Probe` (for doctor) and the ledger migration.

Nothing here talks to a network. The command line runs it directly for a `local` target; for an SSH target it starts the same haulpass on the target in local mode and reads its JSON events back. That is why `customs`, `import`, `housekeeping` and `doctor` need the agent binary on the target, and why the systemd timer can run housekeeping with no client involved.

| Function | Changes the library? |
|---|---|
| `Verify` | no; it records when a whole-library check last finished in `.haulpass/last-verify` |
| `Adopt` | appends ledger lines for files proven equal to their original |
| `Tidy` | deletes expired trash and stale part files, never while a transfer holds the root |
| `Probe` | no |
| migration (`migrate.go`) | writes the new ledger and, when every entry was looked at, moves the old one to `.haulpass/`. It holds the root's lock and notes itself in the lock file |

`Verify`, `Adopt` and the migration read files with a pool of workers (`Workers`: one per processor, 2 to 16).
