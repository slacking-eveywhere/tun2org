package relay

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// testHandshakeCfg is a minimal ssh client config for handshake-error tests.
func testHandshakeCfg() *ssh.ClientConfig {
	return &ssh.ClientConfig{
		User:            "u",
		Auth:            []ssh.AuthMethod{ssh.Password("x")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	}
}

// withShortTimeout runs f with a tiny dial timeout so timeout paths are
// testable without waiting 20s.
func withShortTimeout(t *testing.T, f func()) {
	t.Helper()
	old := sshDialTimeout
	sshDialTimeout = 150 * time.Millisecond
	defer func() { sshDialTimeout = old }()
	f()
}

// TestHandshakeTimeoutProxyDiagnostics: a proxy that stays alive but silent
// (like `ssh bastion -W ...` stuck on a password prompt) must produce a
// timeout error that names the proxy command and explains likely causes.
func TestHandshakeTimeoutProxyDiagnostics(t *testing.T) {
	withShortTimeout(t, func() {
		conn, err := dialProxyCommand(context.Background(), "sleep 30", "10.0.0.9:22")
		if err != nil {
			t.Fatalf("dialProxyCommand: %v", err)
		}
		defer conn.Close()

		_, err = sshHandshake(context.Background(), conn, "10.0.0.9:22", testHandshakeCfg())
		if err == nil {
			t.Fatal("expected handshake timeout")
		}
		msg := err.Error()
		for _, want := range []string{
			"timeout after",
			"proxy command: sleep 30",
			"still running",
			"common causes",
			"user@bastion",
			"10.0.0.9:22",
		} {
			if !strings.Contains(msg, want) {
				t.Errorf("timeout error missing %q:\n%s", want, msg)
			}
		}
		t.Logf("captured error:\n%s", msg)
	})
}

// TestHandshakeTimeoutDirectDiagnostics: a raw TCP connection that accepts but
// never speaks must produce a timeout error pointing at reachability checks.
func TestHandshakeTimeoutDirectDiagnostics(t *testing.T) {
	withShortTimeout(t, func() {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		accepted := make(chan net.Conn, 1)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- c // hold the conn open, never write
		}()

		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		<-accepted

		_, err = sshHandshake(context.Background(), conn, ln.Addr().String(), testHandshakeCfg())
		if err == nil {
			t.Fatal("expected handshake timeout")
		}
		msg := err.Error()
		for _, want := range []string{"timeout after", "no SSH banner", "nc -vz " + ln.Addr().String()} {
			if !strings.Contains(msg, want) {
				t.Errorf("timeout error missing %q:\n%s", want, msg)
			}
		}
	})
}

// TestHandshakeProxyFastExit: a proxy that exits immediately (never silent)
// must produce the fast-failure variant naming the command.
func TestHandshakeProxyFastExit(t *testing.T) {
	conn, err := dialProxyCommand(context.Background(), "false", "10.0.0.9:22")
	if err != nil {
		t.Fatalf("dialProxyCommand: %v", err)
	}
	defer conn.Close()

	_, err = sshHandshake(context.Background(), conn, "10.0.0.9:22", testHandshakeCfg())
	if err == nil {
		t.Fatal("expected handshake failure")
	}
	msg := err.Error()
	if !strings.Contains(msg, "proxy transport closed") {
		t.Errorf("fast-exit error missing 'proxy transport closed':\n%s", msg)
	}
	if !strings.Contains(msg, "proxy command: false") {
		t.Errorf("fast-exit error missing command:\n%s", msg)
	}
	t.Logf("captured error:\n%s", msg)
}
