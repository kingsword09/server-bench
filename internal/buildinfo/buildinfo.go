package buildinfo

import "runtime/debug"

// Revision can be set when packaging a source tree.
var Revision string

func Git() string {
	if Revision != "" {
		return Revision
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		var revision, dirty string
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.modified":
				if setting.Value == "true" {
					dirty = "+dirty"
				}
			}
		}
		if revision != "" {
			return revision + dirty
		}
	}
	return "uncommitted"
}
