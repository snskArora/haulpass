# ledger

The target's record of accepted files: one line per file, `<hex hash>  ./<path>`, the format `sha256sum -c` reads. Appends are locked and synced.

A replaced file gets a new line appended and the later line wins; `Compact` drops the replaced lines afterwards. A root has one ledger: `Other` finds a ledger of another hash, and callers refuse the root with `Mismatch`.
