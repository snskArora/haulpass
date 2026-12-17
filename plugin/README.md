# plugin

The interface between haulpass and its plugins. This package is public so that plugins outside this repository can import it.

| Interface | When it is called |
|---|---|
| `Plugin` | every plugin: `Name()` |
| `Configurer` | once, before any transfer, with the plugin's section of the profile and a way to ask the user |
| `AfterHauler` | on the client after a haul, with the list of stamped files |

| Way in | How |
|---|---|
| Compile-time | the package calls `plugin.Register(name, factory)` from `init`, and the haulpass being built imports it. `plugins/hook` is one. |
| Run-time | a `package main` that exports `func New() plugin.Plugin`, built with `-buildmode=plugin`. It can live in any repository, as long as it is built against the same haulpass source as the binary that loads it. A profile names the `.so` by absolute path. |

Go loads a `.so` only into a haulpass built from the same source, Go version and build flags, on Linux or macOS, with cgo. `haulpass plugin list` says whether a binary can. For the release's `linux-amd64-plugins` archive that means compiling the plugin inside a haulpass checkout at the release's tag, with `-trimpath`; a plugin built in its own module loads only into a haulpass you built yourself from the tree its `go.mod` points at. The steps are in the [wiki](../wiki.md#run-time-plugins).

Extension points planned for v2: preflight checks, filesystem drivers on the target (mergerfs, btrfs), ledger formats.
