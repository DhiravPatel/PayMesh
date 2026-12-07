// Package files stores uploaded and generated files (reconciliation reports, dispute evidence,
// data exports) inside PostgreSQL (spec 04 §4.11.5, 08 §8.5, 16).
//
// Contents are split into chunks of ChunkSize bytes in the file_chunks table, each chunk
// encrypted with the tenant's data key (vault field encryption). The AAD binds tenant,
// environment, file id and chunk number, so chunks cannot be swapped between files or
// reordered; readers additionally verify the total size and the SHA-256 recorded in the files
// row, which detects truncation.
//
// Uploads (POST /v1/admin/files, multipart/form-data with fields file and purpose) are
// deduplicated by checksum per purpose: uploading the same bytes again returns the existing file,
// which makes re-importing a settlement report a no-op (08 §8.5). Generated export files are
// written with a streaming Writer and are not deduplicated.
//
// With Service.Scan set (ClamAV, PAYMESH_CLAMAV_ADDR) every upload is scanned before anything is
// stored; a file that cannot be scanned is refused. The handler is the only way uploads enter
// the store: Put and Writer, which do not scan, are otherwise used for generated files.
//
// Other packages read files with Get, Open (streaming) and ReadAll.
package files
