package relay

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"ntun-ng/internal/config"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// fakeAgent serves a real ssh-agent protocol on a unix socket ($SSH_AUTH_SOCK)
// and returns the key it advertises. Mirrors what ssh-agent does locally.
func fakeAgent(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "agent.sock")
	t.Setenv("SSH_AUTH_SOCK", sock)

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	kr := agent.NewKeyring()
	if err := kr.Add(agent.AddedKey{PrivateKey: key}); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go agent.ServeAgent(kr, c)
		}
	}()
	return key
}

// TestAgentSignersSocketLifecycle pins the socket-lifetime contract that the
// SSH handshake depends on: signers returned by agentSigners() are usable only
// while their connection is open, so the caller must not close it before the
// handshake. Regression for "use of closed network connection" on the agent
// socket during every SSH dial with auth: agent.
func TestAgentSignersSocketLifecycle(t *testing.T) {
	fakeAgent(t)

	conn, signers, err := agentSigners()
	if err != nil {
		t.Fatal(err)
	}
	if len(signers) == 0 {
		t.Fatal("no signers")
	}
	// Signers must work while the socket is held open — this is what the
	// handshake performs after agentSigners() returns.
	if _, err := signers[0].Sign(rand.Reader, []byte("challenge")); err != nil {
		t.Fatalf("signer unusable while socket open: %v", err)
	}
	// Closing the socket kills the signers: documents why the caller keeps it
	// open until the handshake is done.
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := signers[0].Sign(rand.Reader, []byte("challenge")); err == nil {
		t.Fatal("signer still worked after conn.Close: socket lifetime no longer matters (contract changed)")
	}
}

// TestConnectAgentAuthHandshake runs a real SSH public-key handshake over
// agent auth against an in-process server, reproducing the exact failure the
// bug caused ("ssh: handshake failed: agent: ... use of closed network
// connection") if the agent socket is closed too early.
func TestConnectAgentAuthHandshake(t *testing.T) {
	userKey := fakeAgent(t)
	pub, err := ssh.NewPublicKey(&userKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}

	hostKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	hSigner, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	sshCfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), pub.Marshal()) {
				return nil, nil
			}
			return nil, fmt.Errorf("unknown key")
		},
		NoClientAuth: false,
	}
	sshCfg.AddHostKey(hSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			// Complete the handshake server-side, then park the connection so
			// the client-side client stays usable.
			_, _, reqs, err := ssh.NewServerConn(c, sshCfg)
			if err != nil {
				_ = c.Close()
				continue
			}
			go ssh.DiscardRequests(reqs)
		}
	}()

	host, portStr, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portStr)

	// Pin the server's host key so TOFU doesn't touch the real known_hosts.
	cfg := &config.Config{
		Username:      "tester",
		ForwardServer: host,
		ForwardPort:   port,
		Auth:          config.AuthAgent,
		HostKey:       string(ssh.MarshalAuthorizedKey(hSigner.PublicKey())),
	}
	d := &sshDialer{cfg: cfg}
	client, err := d.connect(context.Background())
	if err != nil {
		t.Fatalf("connect with agent auth: %v", err)
	}
	_ = client.Close()
	_ = ln.Close()
	<-done
}

// TestAuthMethodsAgentCloseOwnsSocket ensures the cleanup func returned for
// agent auth actually closes the socket the signers are bound to when run
// (the handshake's caller invokes it after signing is done).
func TestAuthMethodsAgentCloseOwnsSocket(t *testing.T) {
	fakeAgent(t)

	d := &sshDialer{cfg: &config.Config{Auth: config.AuthAgent}}
	methods, closeAgent, err := d.authMethods()
	if err != nil {
		t.Fatal(err)
	}
	if len(methods) == 0 {
		t.Fatal("no auth methods")
	}
	if closeAgent == nil {
		t.Fatal("agent auth must return a socket cleanup func")
	}
	// Nothing observable to assert without the conn; just verify it runs.
	// (The real assertion is in TestConnectAgentAuthHandshake.)
	closeAgent()
}

// TestAuthMethodsPasswordHasNoClose ensures password auth returns no cleanup
// func (no socket to own).
func TestAuthMethodsPasswordHasNoClose(t *testing.T) {
	d := &sshDialer{cfg: &config.Config{Auth: config.AuthPassword}}
	methods, closeAgent, err := d.authMethods()
	if err != nil {
		t.Fatal(err)
	}
	if len(methods) == 0 {
		t.Fatal("no auth methods")
	}
	if closeAgent != nil {
		t.Fatal("password auth must not return a cleanup func")
	}
}

// TestAgentSignersNoSock reports a clear error when SSH_AUTH_SOCK is unset.
func TestAgentSignersNoSock(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")
	if len(os.Getenv("SSH_AUTH_SOCK")) > 0 {
		t.Fatal("test env cleanup failed")
	}
	if _, _, err := agentSigners(); err == nil || !strings.Contains(err.Error(), "SSH_AUTH_SOCK") {
		t.Fatalf("expected SSH_AUTH_SOCK error, got %v", err)
	}
}
