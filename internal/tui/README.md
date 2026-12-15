# tui

The full-screen front end, built on Bubble Tea. It holds no transfer logic: it calls `hauler.Haul` for each queued haul and `hauler.Browse` for the right pane.

| File | Holds |
|---|---|
| `tui.go` | the model, key and mouse handling, connecting, the queue |
| `job.go` | one queued haul and how engine events fold into its progress |
| `view.go` | drawing: panes, bottom panel, modals |
| `format.go` | sizes, clocks, bars, fitting text to cells |

Engine events reach the model through a channel per haul; `job.wait` drains it into one message per redraw, so a fast haul cannot flood the screen.

Tests drive the model directly with key messages against a local target, without a terminal. What the user sees is described in [wiki.md](../../wiki.md#the-tui).
