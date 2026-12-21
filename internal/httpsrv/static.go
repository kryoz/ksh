package httpsrv

import _ "embed"

// indexPage is the whole web client: one file the browser is served, no framework
// and no bundler. It is assembled from the parts in static/src by static/gen, and
// committed as it comes out, so a build needs nothing but the Go toolchain.
//
//go:generate go run ./static/gen static/src static/index.html
//go:embed static/index.html
var indexPage []byte
