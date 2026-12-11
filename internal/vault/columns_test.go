package vault_test

import (
	"context"
	"slices"
	"testing"

	"github.com/paymesh/paymesh/internal/db"
	"github.com/paymesh/paymesh/internal/testdb"
	"github.com/paymesh/paymesh/internal/vault"
)

// Every encrypted column must be in EncryptedColumns, or a DEK rotation leaves its values under the
// retiring key, which DestroyRetired then makes unreadable. Encrypted columns end in _enc.
func TestEncryptedColumnsAreComplete(t *testing.T) {
	d := testdb.New(t)
	var cols [][2]string
	if err := d.System(context.Background(), func(tx db.Tx) error {
		rows, err := tx.Query(context.Background(), `SELECT table_name, column_name FROM information_schema.columns
			WHERE table_schema = current_schema() AND column_name LIKE '%\_enc' AND data_type = 'bytea'
			AND NOT EXISTS (SELECT 1 FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid WHERE c.relname = table_name) -- partitions
			ORDER BY 1, 2`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c [2]string
			if err := rows.Scan(&c[0], &c[1]); err != nil {
				return err
			}
			cols = append(cols, c)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if len(cols) == 0 {
		t.Fatal("no encrypted columns found")
	}
	for _, c := range cols {
		if !slices.ContainsFunc(vault.EncryptedColumns, func(e [3]string) bool { return e[0] == c[0] && e[2] == c[1] }) {
			t.Errorf("%s.%s is not in vault.EncryptedColumns", c[0], c[1])
		}
	}
}
