# hauler

The sending side. `Haul` walks the sources, asks the target what it already has, sends chunks over a pool of streams, and has the target pass each file through customs and stamp it. Progress comes back as events, which the command line prints as text or JSON.

The tests here run client and agent in one process and inject faults: a damaged chunk, a dropped connection, damage on the target's disk.

Details: [wiki](../../wiki.md#a-transfer-step-by-step).
