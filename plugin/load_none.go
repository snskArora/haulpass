//go:build !(cgo && (linux || darwin))

package plugin

import "errors"

// CanLoad reports whether this build can load run-time plugins.
const CanLoad = false

func Load(path string) (Plugin, error) {
	return nil, errors.New("this haulpass cannot load run-time plugins: it needs the plugin flavour of the release, on Linux or macOS")
}
