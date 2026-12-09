package exports

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

// encoder writes export rows.
type encoder interface {
	Write(object string, cols []string, vals []any) error
	Close() error
}

func newEncoder(format string, w io.Writer, objects []string) encoder {
	if format == "jsonl" {
		return &jsonlEncoder{w: bufio.NewWriterSize(w, 64<<10)}
	}
	return newCSVEncoder(w, objects)
}

// csvEncoder writes one CSV file for all requested objects: the first column is "object",
// followed by the union of the objects' columns in the documented order (columns shared by
// several objects, such as id or amount, appear once). Cells of columns an object does not
// have are empty.
type csvEncoder struct {
	w      *csv.Writer
	header []string
	index  map[string]int
	wrote  bool
}

// Header returns the CSV header for a list of objects.
func Header(objects []string) []string {
	h := []string{"object"}
	for _, o := range objects {
		d := defs[o]
		if d == nil {
			continue
		}
		for _, c := range d.cols {
			if !slices.Contains(h, c.name) {
				h = append(h, c.name)
			}
		}
	}
	return h
}

func newCSVEncoder(w io.Writer, objects []string) *csvEncoder {
	e := &csvEncoder{w: csv.NewWriter(w), header: Header(objects), index: map[string]int{}}
	for i, c := range e.header {
		e.index[c] = i
	}
	return e
}

func (e *csvEncoder) writeHeader() error {
	if e.wrote {
		return nil
	}
	e.wrote = true
	return e.w.Write(e.header)
}

func (e *csvEncoder) Write(object string, cols []string, vals []any) error {
	if err := e.writeHeader(); err != nil {
		return err
	}
	rec := make([]string, len(e.header))
	rec[0] = object
	for i, c := range cols {
		rec[e.index[c]] = csvValue(vals[i])
	}
	return e.w.Write(rec)
}

func (e *csvEncoder) Close() error {
	if err := e.writeHeader(); err != nil {
		return err
	}
	e.w.Flush()
	return e.w.Error()
}

// jsonlEncoder writes one JSON object per line with "object" first and the columns in the
// documented order.
type jsonlEncoder struct {
	w *bufio.Writer
}

func (e *jsonlEncoder) Write(object string, cols []string, vals []any) error {
	var b bytes.Buffer
	b.WriteString(`{"object":`)
	o, _ := json.Marshal(object)
	b.Write(o)
	for i, c := range cols {
		k, _ := json.Marshal(c)
		v, err := json.Marshal(jsonValue(vals[i]))
		if err != nil {
			return err
		}
		b.WriteByte(',')
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteString("}\n")
	_, err := e.w.Write(b.Bytes())
	return err
}

func (e *jsonlEncoder) Close() error { return e.w.Flush() }

// maskCSV copies a CSV export, masking the personal data columns.
func maskCSV(dst io.Writer, src io.Reader) error {
	r := csv.NewReader(src)
	r.FieldsPerRecord = -1
	r.ReuseRecord = true
	w := csv.NewWriter(dst)
	header, err := r.Read()
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	pii := map[int]string{}
	for i, h := range header {
		if slices.Contains(PIIColumns, h) {
			pii[i] = h
		}
	}
	if err := w.Write(header); err != nil {
		return err
	}
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		for i, col := range pii {
			if i < len(rec) && rec[i] != "" {
				rec[i] = escapeFormula(MaskPII(col, strings.TrimPrefix(rec[i], "'")))
			}
		}
		if err := w.Write(rec); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

// maskJSONL copies a JSON Lines export, masking personal data in customer and invoice lines.
func maskJSONL(dst io.Writer, src io.Reader) error {
	br := bufio.NewReaderSize(src, 64<<10)
	bw := bufio.NewWriterSize(dst, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			if def := personal(line); def != nil {
				masked, merr := maskLine(line, def)
				if merr != nil {
					return merr
				}
				line = masked
			}
			if _, werr := bw.Write(line); werr != nil {
				return werr
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
	}
	return bw.Flush()
}

// personal is the object of a line with personal data, or nil.
func personal(line []byte) *objectDef {
	for _, name := range []string{"customers", "invoices"} {
		if bytes.HasPrefix(line, []byte(`{"object":"`+defs[name].single+`"`)) {
			return defs[name]
		}
	}
	return nil
}

func maskLine(line []byte, def *objectDef) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(line, &m); err != nil {
		return nil, err
	}
	for _, c := range PIIColumns {
		var s string
		if raw, ok := m[c]; ok && json.Unmarshal(raw, &s) == nil && s != "" {
			m[c], _ = json.Marshal(MaskPII(c, s))
		}
	}
	var b bytes.Buffer
	b.WriteString(`{"object":"` + def.single + `"`)
	for _, c := range def.cols {
		if raw, ok := m[c.name]; ok {
			k, _ := json.Marshal(c.name)
			b.WriteByte(',')
			b.Write(k)
			b.WriteByte(':')
			b.Write(raw)
		}
	}
	b.WriteString("}\n")
	return b.Bytes(), nil
}
