package main

import (
	"context"
	"encoding/base64"
	"io"
	"log/slog"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/notify"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// An e-mail queued before the master key changed can still be sent.
func TestRewrapCoversQueuedMail(t *testing.T) {
	d, ctx := testdb.New(t), context.Background()
	kek := func() vault.KEK {
		raw, err := vault.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		k, err := vault.NewLocalKEK(raw)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	oldK, newK := kek(), kek()
	mail := &notify.Mailer{Transport: notify.Dir{Path: t.TempDir()}, Sealer: vault.New(d, oldK), From: "PayMesh <x@example.com>", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := d.System(ctx, func(tx db.Tx) error {
		return mail.Enqueue(ctx, tx, notify.Message{To: "a@example.com", Subject: "Hello", Text: "Text", Kind: "test"})
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := resealJobs(ctx, d, vault.New(d, newK, oldK)); err != nil || n != 1 {
		t.Fatalf("%d re-sealed, %v", n, err)
	}
	var id, sealed string
	if err := d.System(ctx, func(tx db.Tx) error {
		return tx.QueryRow(ctx, `SELECT payload->>'id', payload->>'sealed' FROM jobs WHERE kind = $1`, notify.JobKind).Scan(&id, &sealed)
	}); err != nil {
		t.Fatal(err)
	}
	blob, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vault.New(d, newK).OpenGlobal(ctx, notify.Purpose(id), blob); err != nil {
		t.Fatal(err)
	}
}
