package adaptersdk

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"testing"
)

func TestEvidenceText(t *testing.T) {
	text := map[string]string{"explanation": " Delivered. ", "customer_name": "Asha", "product_description": "Shoes", "empty": " "}
	if got := EvidenceText(text); got != "Delivered.\nCustomer name: Asha\nProduct description: Shoes" {
		t.Fatalf("%q", got)
	}
	if got := EvidenceText(text, "customer_name", "product_description"); got != "Delivered." {
		t.Fatalf("%q", got)
	}
}

func TestEvidenceForm(t *testing.T) {
	body, ct, err := EvidenceForm(map[string]string{"purpose": "x"}, EvidenceFile{Name: "bill\r\n\"é.exe", ContentType: "application/pdf", Data: []byte("%PDF")})
	if err != nil {
		t.Fatal(err)
	}
	_, params, _ := mime.ParseMediaType(ct)
	r := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	got := map[string]string{}
	for {
		p, err := r.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p)
		got[p.FormName()] = p.FileName() + "|" + string(b)
	}
	if got["purpose"] != "|x" || got["file"] != "bill____.pdf|%PDF" {
		t.Fatalf("%q", got)
	}
}

func TestNotSubmitted(t *testing.T) {
	in := &AdapterError{Class: ErrTimeout, ReachedProvider: ReachMaybe, Err: errors.New("x")}
	if ae := AsAdapterError(NotSubmitted(in)); !ae.NotProcessed || ae.Class != ErrTimeout || in.NotProcessed {
		t.Fatalf("%+v %+v", ae, in)
	}
}
