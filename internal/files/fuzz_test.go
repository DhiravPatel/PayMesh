package files

import "testing"

// FuzzParseForm (REQ-SEC-006): the multipart upload parser never panics, never returns more
// than the file limit, and always yields a safe display name.
func FuzzParseForm(f *testing.F) {
	const b = "XyZ"
	for _, s := range []string{
		"--XyZ\r\nContent-Disposition: form-data; name=\"purpose\"\r\n\r\nreconciliation_report\r\n--XyZ\r\nContent-Disposition: form-data; name=\"file\"; filename=\"r.csv\"\r\nContent-Type: text/csv\r\n\r\na,b\n1,2\r\n--XyZ--\r\n",
		"--XyZ\r\nContent-Disposition: form-data; name=\"file\"; filename=\"../../etc/passwd\"\r\n\r\nx\r\n--XyZ--\r\n",
		"--XyZ\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a\\x00b\"\r\n\r\nx\r\n--XyZ\r\nContent-Disposition: form-data; name=\"file\"\r\n\r\ny\r\n--XyZ--\r\n",
		"--XyZ\r\nContent-Disposition: form-data; name=\"evil\"\r\n\r\nx\r\n--XyZ--\r\n",
		"--XyZ--\r\n", "", "garbage",
	} {
		f.Add([]byte(s))
	}
	const limit = 64
	f.Fuzz(func(t *testing.T, body []byte) {
		form, err := parseForm(body, b, limit)
		if err != nil {
			return
		}
		if int64(len(form.data)) > limit {
			t.Fatalf("returned %d bytes, limit %d", len(form.data), limit)
		}
		if len(form.purpose) > 64 {
			t.Fatalf("purpose of %d bytes", len(form.purpose))
		}
		if form.hasFile {
			name := sanitizeFilename(form.filename)
			for _, r := range name {
				if r < 0x20 || r == 0x7f || r == '/' {
					t.Fatalf("unsafe display name %q from %q", name, form.filename)
				}
			}
			if len(name) == 0 || len(name) > 255 {
				t.Fatalf("display name length %d from %q", len(name), form.filename)
			}
		}
	})
}
