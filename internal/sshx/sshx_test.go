package sshx

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kevinburke/ssh_config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestResolveHost(t *testing.T) {
	cfg, err := ssh_config.Decode(strings.NewReader("Host bastion\n  HostName 10.0.0.5\n  User deploy\n  Port 2222\n  IdentityFile ~/.ssh/id_x\n  ProxyJump jump\n"))
	if err != nil {
		t.Fatal(err)
	}
	h := ResolveHost("bastion", cfg)
	if h.HostName != "10.0.0.5" || h.User != "deploy" || h.Port != 2222 || h.ProxyJump != "jump" || !strings.HasSuffix(h.IdentityFiles[0], ".ssh/id_x") {
		t.Fatalf("%+v", h)
	}
	u := ResolveHost("other", cfg)
	if u.HostName != "other" || u.Port != 22 {
		t.Fatalf("%+v", u)
	}
}

// testServer is a minimal SSH server supporting direct-tcpip forwarding.
type testServer struct {
	addr     string
	hostKey  ssh.Signer
	forwards atomic.Int32
}

func newTestServer(t *testing.T, clientKey ssh.PublicKey, extraHostKeys ...ssh.Signer) *testServer {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	hk, _ := ssh.NewSignerFromKey(priv)
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if string(k.Marshal()) == string(clientKey.Marshal()) {
			return nil, nil
		}
		return nil, fmt.Errorf("denied")
	}}
	for _, k := range extraHostKeys {
		cfg.AddHostKey(k) // offered too, but not in known_hosts
	}
	cfg.AddHostKey(hk)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	s := &testServer{addr: ln.Addr().String(), hostKey: hk}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go s.handle(c, cfg)
		}
	}()
	return s
}

func (s *testServer) handle(c net.Conn, cfg *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "direct-tcpip" {
			nc.Reject(ssh.UnknownChannelType, "no")
			continue
		}
		d := nc.ExtraData()
		hl := binary.BigEndian.Uint32(d)
		host := string(d[4 : 4+hl])
		port := binary.BigEndian.Uint32(d[4+hl:])
		target, err := net.Dial("tcp", net.JoinHostPort(host, fmt.Sprint(port)))
		if err != nil {
			nc.Reject(ssh.ConnectionFailed, err.Error())
			continue
		}
		s.forwards.Add(1)
		ch, r, _ := nc.Accept()
		go ssh.DiscardRequests(r)
		go func() { io.Copy(ch, target); ch.CloseWrite() }()
		go func() { io.Copy(target, ch); target.Close() }()
	}
}

func echoServer(t *testing.T) string {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	return ln.Addr().String()
}

type fixture struct {
	dir  string
	opts Options
}

func setup(t *testing.T, sshConfig string, servers ...*testServer) fixture {
	dir := t.TempDir()
	var kh strings.Builder
	for _, s := range servers {
		kh.WriteString(knownhosts.Line([]string{knownhosts.Normalize(s.addr)}, s.hostKey.PublicKey()) + "\n")
	}
	os.WriteFile(filepath.Join(dir, "known_hosts"), []byte(kh.String()), 0o600)
	os.WriteFile(filepath.Join(dir, "config"), []byte(sshConfig), 0o600)
	return fixture{dir, Options{ConfigPath: filepath.Join(dir, "config"), KnownHostsPath: filepath.Join(dir, "known_hosts")}}
}

func clientKey(t *testing.T) (agent.Agent, ssh.PublicKey) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	ag := agent.NewKeyring()
	ag.Add(agent.AddedKey{PrivateKey: priv})
	s, _ := ssh.NewSignerFromKey(priv)
	return ag, s.PublicKey()
}

func hostPort(addr string) (string, string) { h, p, _ := net.SplitHostPort(addr); return h, p }

func roundTrip(t *testing.T, c *ssh.Client, addr string) {
	conn, err := c.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write([]byte("ping"))
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("round trip: %q %v", buf, err)
	}
}

func TestDialDirectTCPIP(t *testing.T) {
	ag, pub := clientKey(t)
	s := newTestServer(t, pub)
	h, p := hostPort(s.addr)
	f := setup(t, fmt.Sprintf("Host box\n  HostName %s\n  Port %s\n  User me\n", h, p), s)
	f.opts.Agent = ag
	c, err := Dial(context.Background(), "box", f.opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	roundTrip(t, c, echoServer(t))
}

// A host with several key types, recorded in known_hosts by only one of
// them, must not look like a mismatch (Go would otherwise ask for ECDSA).
func TestDialPartialKnownHosts(t *testing.T) {
	ag, pub := clientKey(t)
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecSigner, _ := ssh.NewSignerFromKey(ec)
	s := newTestServer(t, pub, ecSigner)
	h, p := hostPort(s.addr)
	f := setup(t, fmt.Sprintf("Host box\n  HostName %s\n  Port %s\n", h, p), s)
	f.opts.Agent = ag
	c, err := Dial(context.Background(), "box", f.opts)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

func TestDialUnknownHostKey(t *testing.T) {
	ag, pub := clientKey(t)
	s := newTestServer(t, pub)
	h, p := hostPort(s.addr)
	f := setup(t, fmt.Sprintf("Host box\n  HostName %s\n  Port %s\n", h, p)) // empty known_hosts
	f.opts.Agent = ag
	_, err := Dial(context.Background(), "box", f.opts)
	var hk *HostKeyUnknownError
	if !errors.As(err, &hk) || !strings.HasPrefix(hk.Fingerprint, "SHA256:") || hk.Host != "box" {
		t.Fatalf("%v", err)
	}
}

func TestDialProxyJump(t *testing.T) {
	ag, pub := clientKey(t)
	jump := newTestServer(t, pub)
	target := newTestServer(t, pub)
	jh, jp := hostPort(jump.addr)
	th, tp := hostPort(target.addr)
	cfg := fmt.Sprintf("Host jump\n  HostName %s\n  Port %s\nHost inner\n  HostName %s\n  Port %s\n  ProxyJump jump\n", jh, jp, th, tp)
	f := setup(t, cfg, jump, target)
	f.opts.Agent = ag
	c, err := Dial(context.Background(), "inner", f.opts)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	roundTrip(t, c, echoServer(t))
	if jump.forwards.Load() != 1 {
		t.Fatalf("jump forwards = %d", jump.forwards.Load())
	}
}
