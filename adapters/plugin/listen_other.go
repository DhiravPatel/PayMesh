//go:build !unix

package adapterplugin

import (
	"errors"
	"net"
)

// ListenUnix is not supported here: run the plugin as a sidecar with mutual TLS.
func ListenUnix(string) (net.Listener, error) {
	return nil, errors.New("Unix socket plugins need Linux or macOS: use PAYMESH_PLUGIN_ADDR with mutual TLS")
}
