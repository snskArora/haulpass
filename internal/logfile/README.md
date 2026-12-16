# logfile

A plain text log of what haulpass told the user, capped at a number of lines (70000).

| Point | How |
|---|---|
| Writing | one append per line, under a file lock, so several haulpass processes can share the file |
| The cap | the lines are counted when the file is opened and every 1000 lines written; over the cap, the file is rewritten in place with the newest nine tenths |
| Where | `Path()`: `HAULPASS_LOG`, else the user's state folder |

The command line front end copies its output into it (`cmd/haulpass/journal.go`); the TUI hands over its log panel. What the user sees is in [wiki.md](../../wiki.md#the-log-file).
