package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/paymesh/paymesh/internal/files"
)

// clamAVProblem reports why uploads cannot be scanned by the clamd daemon at addr
// (PAYMESH_CLAMAV_ADDR): while it fails, every upload is refused with 503. An empty addr means
// that scanning is off and is not a problem.
func clamAVProblem(ctx context.Context, addr string) error {
	if addr == "" {
		return nil
	}
	err := (&files.ClamAV{Addr: addr, Timeout: 10 * time.Second}).Ping(ctx)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrPermission):
		return fmt.Errorf("PAYMESH_CLAMAV_ADDR %s: %w: the PayMesh user needs access to the clamd socket", addr, err)
	}
	return fmt.Errorf("PAYMESH_CLAMAV_ADDR %s: %w: uploads are refused until clamd answers", addr, err)
}
