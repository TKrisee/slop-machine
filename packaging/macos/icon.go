// Package macos holds the logo as the menu bar wants it.
package macos

import _ "embed"

// Icon is the logo's shape at twice its size of 21 by 18 points. macOS colours
// it to fit the menu bar.
//
//go:embed menubar.png
var Icon []byte
