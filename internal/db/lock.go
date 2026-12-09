package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"
)

// lockTTL is how long a lock outlives a process that died.
const lockTTL = 45 * time.Second

// TryLock takes the lock called key for work that outlasts one transaction. ok=false means somebody
// else holds it. It keeps no database connection. unlock must be called.
func (d *DB) TryLock(ctx context.Context, key string) (unlock func(), ok bool, err error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return nil, false, err
	}
	owner, ttl := hex.EncodeToString(b), lockTTL.String()
	err = d.System(ctx, func(tx Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO locks (key, owner, until) VALUES ($1, $2, now() + $3::interval)
			ON CONFLICT (key) DO UPDATE SET owner = EXCLUDED.owner, until = EXCLUDED.until WHERE locks.until < now()`, key, owner, ttl)
		ok = err == nil && tag.RowsAffected() == 1
		return err
	})
	if err != nil || !ok {
		return nil, false, err
	}
	bg := context.WithoutCancel(ctx)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(lockTTL / 5)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				c, cancel := context.WithTimeout(bg, lockTTL/5)
				_ = d.System(c, func(tx Tx) error { // a missed renewal is made up by the next one
					_, err := tx.Exec(c, `UPDATE locks SET until = now() + $3::interval WHERE key = $1 AND owner = $2`, key, owner, ttl)
					return err
				})
				cancel()
			}
		}
	}()
	return func() {
		close(stop)
		<-done
		c, cancel := context.WithTimeout(bg, 5*time.Second)
		defer cancel()
		_ = d.System(c, func(tx Tx) error { // otherwise it runs out
			_, err := tx.Exec(c, `DELETE FROM locks WHERE key = $1 AND owner = $2`, key, owner)
			return err
		})
	}, true, nil
}
