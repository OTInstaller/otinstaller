//go:build windows

package backend

import (
	"path/filepath"

	"golang.org/x/sys/windows/registry"
)

// savedPathDirs returns the directories of the PATH that Windows keeps in
// the registry, for the machine and for the user: what a terminal opened
// now would get.
func savedPathDirs() []string {
	var dirs []string
	for _, where := range []struct {
		root registry.Key
		path string
	}{
		{registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`},
		{registry.CURRENT_USER, `Environment`},
	} {
		key, err := registry.OpenKey(where.root, where.path, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		value, _, err := key.GetStringValue("Path")
		key.Close()
		if err != nil {
			continue
		}
		// Entries such as %SystemRoot%\system32 are stored unexpanded.
		if expanded, err := registry.ExpandString(value); err == nil {
			value = expanded
		}
		dirs = append(dirs, filepath.SplitList(value)...)
	}
	return dirs
}
