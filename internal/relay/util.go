package relay

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// agentHash returns the first 8 hex chars of sha256(data), used as a stable
// cache version tag in the remote agent filename.
func agentHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:8]
}

// agentSigners connects to the local ssh-agent ($SSH_AUTH_SOCK) and returns
// the underlying connection plus the agent's signers. The signers are bound
// to that connection (x/crypto agent signers hold a back-reference to the
// socket), so the caller must keep it open until the SSH handshake that uses
// the signers has finished, and close it afterwards. Closing it earlier makes
// every Sign() fail with "use of closed network connection".
func agentSigners() (net.Conn, []ssh.Signer, error) {
	sock := os.Getenv("SSH_AUTH_SOCK")
	if sock == "" {
		return nil, nil, fmt.Errorf("SSH_AUTH_SOCK not set")
	}
	conn, err := net.Dial("unix", sock)
	if err != nil {
		return nil, nil, fmt.Errorf("dial agent socket: %w", err)
	}
	a := agent.NewClient(conn)
	signers, err := a.Signers()
	if err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("list signers: %w", err)
	}
	return conn, signers, nil
}

// shellQuote single-quotes a string for safe inclusion in a remote shell
// command. This is the classic single-quote-escape idiom.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// parentDir returns the directory portion of a remote path, using path (which
// matches POSIX shell semantics on the remote host).
func parentDir(p string) string {
	return path.Dir(p)
}
