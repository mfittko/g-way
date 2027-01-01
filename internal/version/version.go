// Package version holds the version of the program.
package version

import (
	"cmp"
	"os"
)

// Version is the value of GWAY_VERSION at the start, which the image sets. Without it, the value is "dev".
var Version = cmp.Or(os.Getenv("GWAY_VERSION"), "dev")
