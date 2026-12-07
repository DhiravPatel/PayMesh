// Package docscheck keeps the documentation in step with the code. It has no code of its own: its
// tests run with `go test ./...` and fail, naming file:line, when the documentation
//
//   - links to a file or Markdown heading that does not exist,
//   - names a PAYMESH_* environment variable that nothing reads, or omits one that internal/config
//     reads from docs/reference/configuration.md,
//   - uses a `paymesh <command> [<subcommand>]` that the CLI does not dispatch, or
//   - names an event type that is not in the event catalogue (internal/webhooks.EventTypes).
//
// It also fails when the published event contract (api/events/<version>/index.json and its schema
// files, and the EventType enum and webhooks section of api/openapi.yaml) lists a different set of
// event types from the catalogue.
//
// The checked documents are listed in docs_test.go. docs/PayMesh_Specification.md is not checked:
// it is the requirements source, not a description of this release.
package docscheck
