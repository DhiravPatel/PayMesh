// Package web embeds the browser builds served by the API process: the dashboard SPA
// (web/dashboard/dist, served at /dashboard/) and checkout.js (web/checkout/dist, served at
// /checkout/v1/checkout.js).
//
// The dist directories are produced by `make web`. On a fresh clone they hold only a .gitkeep
// placeholder so this package always compiles; the server then answers the dashboard and
// checkout.js routes with a "not built" response instead of failing.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dashboard/dist all:checkout/dist
var dist embed.FS

// Dashboard returns the dashboard build (index.html, assets/...).
func Dashboard() fs.FS { return sub("dashboard/dist") }

// Checkout returns the checkout.js build (checkout.js, checkout.js.sri, provider.js).
func Checkout() fs.FS { return sub("checkout/dist") }

func sub(dir string) fs.FS {
	f, err := fs.Sub(dist, dir)
	if err != nil { // only possible for an invalid path literal
		panic("web: " + err.Error())
	}
	return f
}
