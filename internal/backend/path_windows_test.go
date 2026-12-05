//go:build windows

package backend

import (
	"strings"
	"testing"
)

func TestSavedPathHoldsTheSystemDirectory(t *testing.T) {
	dirs := savedPathDirs()
	for _, d := range dirs {
		if strings.Contains(d, "%") {
			t.Errorf("%q was not expanded", d)
		}
		if strings.EqualFold(strings.TrimRight(d, `\`), `C:\Windows\system32`) || strings.HasSuffix(strings.ToLower(strings.TrimRight(d, `\`)), `\system32`) {
			return
		}
	}
	t.Errorf("the saved PATH has no system32 directory: %v", dirs)
}
