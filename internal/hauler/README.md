# hauler

The sending side. `Haul` walks the sources, asks the target what it already has, sends chunks over a pool of streams, and has the target pass each file through customs and stamp it. Progress comes back as events, which the command line prints as text or JSON.

| Step | How |
|---|---|
| Preflight | sorts the sources into "send now" (the target has nothing at that path) and "compare" (its ledger lists the path) |
| Comparison | runs in the background while sending goes on: each original is hashed here, then skipped, handed to the sender, or held back as a conflict. One reader when the source disk is spinning, else up to 8 |
| Conflicts | never stop the haul; they come back at the end as a `ConflictError` with the paths. `Options.Only` limits a rerun to those paths |
| Free space | checked up front for the first set, and per file for each one that joins later. It is the room where the files land: the target measures it at the destination folder or the deepest folder above it that exists, not at the root, and reports the tightest filesystem when the files land on several |

`Browse` is the read-only listing the TUI's right pane uses; `Manifest` hashes originals for `import`.

The tests here run client and agent in one process and inject faults: a damaged chunk, a dropped connection, damage on the target's disk.

Details: [wiki](../../wiki.md#a-transfer-step-by-step).
