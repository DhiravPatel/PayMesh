package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"
)

func TestClamAVProblem(t *testing.T) {
	ctx := context.Background()
	if err := clamAVProblem(ctx, ""); err != nil {
		t.Fatalf("scanning off: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			r := bufio.NewReader(c)
			if cmd, _ := r.ReadString(0); cmd == "zPING\x00" {
				_, _ = io.WriteString(c, "PONG\x00")
			} else {
				// The check stream: one chunk, then the zero length.
				_, _ = r.ReadString('\n')
				_, _ = io.ReadFull(r, make([]byte, 4))
				_, _ = io.WriteString(c, "stream: OK\x00")
			}
			_ = c.Close()
		}
	}()
	addr := ln.Addr().String()
	if err := clamAVProblem(ctx, addr); err != nil {
		t.Fatalf("working clamd: %v", err)
	}
	_ = ln.Close()
	if err := clamAVProblem(ctx, addr); err == nil || !strings.Contains(err.Error(), "PAYMESH_CLAMAV_ADDR") {
		t.Fatalf("clamd down: %v", err)
	}
	if err := clamAVProblem(ctx, "unix:/nonexistent/clamd.sock"); err == nil {
		t.Fatal("missing socket accepted")
	}
}
