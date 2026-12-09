//go:build !unix

package plugins

import (
	"errors"
	"io"
)

type process struct {
	done chan struct{}
}

func (p *process) err() error { return nil }

func spawn(Plugin, []string, string, func(string, io.Reader)) (*process, error) {
	return nil, errors.New("PayMesh launches plugins on Linux and macOS only: run the plugin as a sidecar (address with mutual TLS)")
}

func (p *process) stop() {}

func canDial(string) bool { return false }
