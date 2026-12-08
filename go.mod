module github.com/paymesh/paymesh

// The patch level is a floor for the standard library: go1.26.11 fixes the standard-library
// vulnerabilities govulncheck reports as reachable from PayMesh in earlier 1.26 releases.
go 1.26.11

// Node.js dependency trees of the web apps are not Go packages.
ignore (
	./web/checkout/node_modules
	./web/dashboard/node_modules
)

require (
	github.com/jackc/pgx/v5 v5.13.0
	golang.org/x/crypto v0.60.0
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.3 // indirect
	github.com/kr/text v0.2.0 // indirect
	github.com/rogpeppe/go-internal v1.16.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
)
