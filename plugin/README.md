# plugin

The interface between haulpass and its plugins. This package is public so that plugins outside this repository can import it, and the protocol below is public so that a plugin needs neither this package nor Go.

| What a plugin can do | When haulpass calls it |
|---|---|
| name itself | at the start |
| configure | once, before any transfer, with the plugin's section of the profile and a way to ask the user |
| after haul | on the client after a haul, with the list of stamped files |

| Way in | How |
|---|---|
| Built in | a Go package calls `plugin.Register(name, factory)` from `init`, and the haulpass being built imports it. `plugins/hook` is one. |
| A program | any executable that speaks the protocol below. A profile names it by absolute path. It runs on the machine haulpass runs on, with your rights. |

A program keeps working across haulpass releases, Go versions and platforms. Only a change of the protocol version can break it, and haulpass says so by name when that happens.

## A plugin in Go

```go
package main

import "github.com/snskArora/haulpass/plugin"

func main() { plugin.Serve(&Mine{}) }
```

`Mine` implements `plugin.Plugin` and whichever of `plugin.Configurer` and `plugin.AfterHauler` it needs. Build it with a plain `go build`; cgo is not needed. While `Serve` runs, what the program prints to `os.Stdout` is sent to standard error, so a stray print cannot disturb the protocol. `plugin.Serve(p, plugin.OverSocket())` chooses the socket transport.

## A plugin in any language

[examples/example.py](examples/example.py) is a complete plugin in Python and [examples/example.sh](examples/example.sh) one in POSIX shell. Both are run by the tests of this package. `haulpass plugin check <program>` starts a plugin, shakes hands and reports what it said, which is the quickest test while writing one. A plugin can also be tried by hand, without haulpass: `printf '%s\n' '{"call":"hello","protocols":[1]}' | ./myplugin` prints its hello reply.

On Linux and macOS a script needs the executable bit and a first line such as `#!/usr/bin/env python3`. On Windows haulpass can only start what Windows itself can start, such as an `.exe`.

## The protocol, version 1

### Rules

| Rule | Detail |
|---|---|
| Lifetime | haulpass starts the program once, without arguments, and keeps it until haulpass exits. In the TUI that spans many hauls. |
| Messages | one JSON object per line, UTF-8, ended by a newline. Never a newline inside a message. Blank lines are ignored. |
| Direction | haulpass writes to the program's standard input and reads its standard output. |
| Turns | haulpass sends a call and waits for one reply. The plugin never speaks first. A message nobody asked for ends the plugin. |
| Standard output | carries protocol messages only. Flush after each one. Anything else there ends the plugin. |
| Standard error | free. Each line goes to the haulpass log file with the plugin's name in front (`haulpass plugin check` prints it to the terminal). The last lines are shown when the plugin stops unexpectedly. |
| Unknown fields | ignore them. haulpass does the same. New fields can appear in any message without a new protocol version. |
| Unknown calls | haulpass only sends the calls a plugin lists in `supports`. Answer any other with `{"ok":false,"error":"..."}`. |
| The end | haulpass closes the program's input (or the socket). Exit then. A program still running two seconds later is killed, on Linux and macOS together with the processes it started. Processes left behind by a plugin that exits by itself are not touched. |
| Size | a message from the plugin may be 1 MiB at most. A message to the plugin has no limit: a report lists every stamped file. |
| Time | the handshake must finish in 10 seconds, `configure` in 1 minute (the time a question waits for the user does not count), `after_haul` in 5 minutes. A plugin that is late is killed. |
| Secrets | an answer marked secret reaches the plugin over this channel only. Keep it in memory. Never write it to disk. |

The program inherits haulpass's environment and working folder. On Linux and macOS it runs in a process group of its own, so Ctrl-C in the terminal reaches haulpass and not the plugin: haulpass still reports the files stamped before the interruption.

### hello

The first call. haulpass lists the protocol versions it speaks; the plugin picks one and describes itself.

```
-> {"call":"hello","protocols":[1],"haulpass":"1.0.0"}
<- {"protocol":1,"name":"jellyfin","supports":["configure","after_haul"]}
```

| Field of the reply | Meaning |
|---|---|
| `protocol` | the version the plugin will speak, one of those offered. |
| `name` | the plugin's name: letters, digits, `-` and `_`, at most 64. It selects the settings section `[profile.<profile>.plugin.<name>]` and appears in every line haulpass prints about the plugin. |
| `supports` | the calls the plugin answers: `configure`, `after_haul`. Leave it out and haulpass calls nothing. |
| `transport` | `stdio` (the default when absent) or `socket`. |

A plugin that speaks none of the offered versions replies `{"ok":false,"error":"..."}` and haulpass reports the error.

### The socket transport

A plugin that wants its standard output for itself asks for a socket in its hello reply. haulpass creates a Unix socket in a folder only the user can enter and sends its path as one more call on standard input:

```
<- {"protocol":1,"name":"jellyfin","supports":["after_haul"],"transport":"socket"}
-> {"call":"connect","socket":"/run/user/1000/haulpass-123456/s"}
```

The plugin connects to that path within 10 seconds and sends no reply to `connect`. From then on every message travels over the socket, with the same rules, and the plugin's standard output is treated like its standard error. haulpass removes the socket's file and folder as soon as the plugin has connected. The hello reply itself always travels over standard output, so standard output has to stay clean until then.

### configure

Sent once per start when the plugin supports it, before any file moves. `settings` holds the plugin's section of the profile; every value is a string, and the object is empty when the profile has no such section.

```
-> {"call":"configure","settings":{"url":"http://host:8096"}}
<- {"ok":true}
```

A refusal stops the run before anything is sent: `{"ok":false,"error":"url is not an address"}`.

Before its reply the plugin may put questions to the user, one at a time:

```
<- {"ask":"Jellyfin API key for http://host:8096","secret":true}
-> {"answer":"..."}
```

Questions belong to `configure`: one put during any other call is answered with an error. A secret answer is not echoed while typed. When haulpass cannot ask (no terminal, or a profile opened later inside the TUI) the reply is `{"error":"..."}` with no `answer`; the plugin then does without or refuses its configuration. An empty answer is `{"answer":""}`.

### after_haul

Sent when a haul has finished. `haulpass haul` sends it after every run that reached the target, also one that stamped nothing or was interrupted. The TUI sends it only for a haul that stamped at least one file. A plugin that acts on new files does nothing when `stamped` is empty.

```
-> {"call":"after_haul","report":{"profile":"library","target":"user@host","root":"/srv/library","dest":"films","stamped":["films/a.mkv"],"skipped":0,"failed":0,"bytes":1048576}}
<- {"ok":true,"note":"library scan started"}
```

| Field of the report | Meaning |
|---|---|
| `profile` | the profile's name, empty when the haul was given by flags alone |
| `target`, `root`, `dest` | where the files went: the target as in the profile (`local` or `user@host`), the root folder there, and the destination below the root |
| `stamped` | the files this haul stamped, as paths below the root with `/` between the parts. Empty when nothing was stamped. |
| `skipped`, `failed` | counts of files already on the target, and of files that did not make it |
| `bytes` | the size of the stamped files together, in bytes |

`note` is one line shown to the user; leave it out or empty to show nothing. A failure, `{"ok":false,"error":"..."}`, is shown as a warning and nothing more: the files are stamped already, and the plugin stays in use.

## What haulpass does when a plugin misbehaves

| The plugin | haulpass |
|---|---|
| is missing, not executable or not a plugin | stops before anything is sent; `haulpass doctor` shows the same |
| stops or crashes during a call | reports it with the exit status and the last lines of standard error. A single `haul` carries on without it. The TUI starts it again for the next haul; a secret it had asked for is gone, so a plugin that has to ask reports that it cannot. |
| does not answer in time | kills it and reports that |
| writes something that is no message | kills it and shows the start of what it wrote |

Extension points planned for v2: preflight checks, filesystem drivers on the target (mergerfs, btrfs), ledger formats.
