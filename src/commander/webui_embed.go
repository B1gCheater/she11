package commander

import "embed"

// webAssets holds the complete WebUI frontend, including the vendored
// xterm.js + FitAddon. It is compiled into the binary so --webui needs no
// external files at runtime and stays compatible with CGO_ENABLED=0 builds.
//
//go:embed all:webassets
var webAssets embed.FS
