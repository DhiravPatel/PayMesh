package db

import "time"

// SetMigrationLockTimeout changes migrationLockTimeout and returns the old value.
func SetMigrationLockTimeout(d time.Duration) time.Duration {
	old := migrationLockTimeout
	migrationLockTimeout = d
	return old
}
