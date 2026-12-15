# config

The config file: a `[base]`, named profiles, and standalone profile files referenced by absolute path. `Resolve` layers base, then the profile's section, then its file. Edits that add a reference or change the default touch only that line; every change is checked before it is written.

Details: [wiki](../../wiki.md#config).
