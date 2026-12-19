package db

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// A migration that lost a lock, by a timeout or as the victim of a deadlock, is tried again; others are not.
func TestLockConflictsAreRetried(t *testing.T) {
	for code, want := range map[string]bool{"55P03": true, "40P01": true, "23505": false, "42P01": false} {
		if got := isLockConflict(fmt.Errorf("migration: %w", &pgconn.PgError{Code: code})); got != want {
			t.Errorf("%s: %v", code, got)
		}
	}
	if isLockConflict(errors.New("down")) || isLockConflict(nil) {
		t.Error("not a lock conflict")
	}
}
