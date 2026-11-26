package file

import (
	"path/filepath"
	"strings"
)

func format(name string) string {
	return strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
}
