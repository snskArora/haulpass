# agent

The receiving side, started as `haulpass agent`. It serves one stream: writes hauled chunks into a part file, sends the finished file through [customs](../customs/README.md), and on a pass renames it into place and stamps the ledger. Every path is confined to the root.

Details: [wiki](../../wiki.md#ground-rules).
