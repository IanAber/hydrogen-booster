package main

import (
	_ "embed"
	"strings"
)

// versionFile is the VERSION file at the project root, compiled into the
// binary. It holds MAJOR.MINOR.PATCH; the git pre-commit hook in
// .githooks bumps PATCH on every commit, so each commit - and each build
// made from it - carries its own number. Change MAJOR/MINOR by editing
// the file by hand.
//
//go:embed VERSION
var versionFile string

// Version is this build's version number, e.g. "1.0.31".
func Version() string {
	return strings.TrimSpace(versionFile)
}
