// Package exports produces asynchronous data exports (04 §4.11.8, 09 §9.6).
//
// POST /v1/admin/exports queues an export.build job. The job streams the requested objects
// for [from, to) into an encrypted file (internal/files, purpose "export") in CSV or JSON
// Lines, reading each object type in id order in short read transactions. Files expire
// after Retention (7 days by default); the retention job then marks the export expired and
// purges the file.
//
// CSV layout: the first column is "object" (payment, refund, ...), followed by the union of
// the requested objects' documented columns; cells of columns an object does not have are
// empty. Cells that a spreadsheet would evaluate as a formula are prefixed with an
// apostrophe. JSON Lines: one object per line, "object" first. Timestamps are RFC 3339 UTC
// with milliseconds; amounts are integer minor units.
//
// Personal data (customer name, email, phone) is written in clear only when the creator
// holds customers:read_pii; a download by a principal without that scope is masked on the
// fly. Creation and every download are audited.
package exports
