package httpsrv

import _ "embed"

// indexPage is the whole web client: one file, no build step, no framework.
//
//go:embed static/index.html
var indexPage []byte
