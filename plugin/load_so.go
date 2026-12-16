//go:build cgo && (linux || darwin)

package plugin

import (
	"fmt"
	goplugin "plugin"
)

// CanLoad reports whether this build can load run-time plugins.
const CanLoad = true

// Load opens a run-time plugin. The .so must be built from the same haulpass source, with the same Go version
// and build flags as this binary; Go refuses anything else.
func Load(path string) (Plugin, error) {
	lib, err := goplugin.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	sym, err := lib.Lookup("New")
	if err != nil {
		return nil, fmt.Errorf("%s exports no New function: %w", path, err)
	}
	make, ok := sym.(func() Plugin)
	if !ok {
		return nil, fmt.Errorf("%s: New has type %T, want func() plugin.Plugin", path, sym)
	}
	return make(), nil
}
