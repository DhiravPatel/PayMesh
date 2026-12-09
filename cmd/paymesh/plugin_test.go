//go:build unix

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestPluginCheckFailsWhenAPluginDoesNotStart: `paymesh plugin check` must fail for a plugin that
// cannot be started, also one that is not required (PayMesh would run without it).
func TestPluginCheckFailsWhenAPluginDoesNotStart(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "pmchk-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	file := filepath.Join(dir, "plugins.yaml")
	if err := os.WriteFile(file, []byte("plugins:\n  - code: ghost\n    command: [/nonexistent/ghost-plugin]\n    required: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PAYMESH_PLUGIN_DIR", dir)
	if err := cmdPluginCheck(context.Background(), []string{"--file", file, "--development"}); err == nil {
		t.Fatal("a plugin that did not start passed the check")
	}
}
