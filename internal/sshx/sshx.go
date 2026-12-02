// Package sshx dials SSH hosts the way OpenSSH would: ~/.ssh/config aliases,
// ssh-agent, identity files, ProxyJump, and strict known_hosts checking.
package sshx

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kevinburke/ssh_config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

type HostConfig struct {
	Alias, HostName, User string
	Port                  int
	IdentityFiles         []string
	ProxyJump             string
}

type HostKeyUnknownError struct{ Host, Fingerprint string }

func (e *HostKeyUnknownError) Error() string {
	return fmt.Sprintf("unknown host key for %s (%s)", e.Host, e.Fingerprint)
}

type Options struct {
	ConfigPath     string        // default ~/.ssh/config
	KnownHostsPath string        // default ~/.ssh/known_hosts
	Agent          agent.Agent   // default: $SSH_AUTH_SOCK if set
	Timeout        time.Duration // per hop, default 10s
}

func home() string { h, _ := os.UserHomeDir(); return h }

func expand(p string) string {
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home(), p[2:])
	}
	return p
}

// ResolveHost applies ssh_config rules for alias. cfg may be nil.
func ResolveHost(alias string, cfg *ssh_config.Config) HostConfig {
	get := func(k string) string {
		if cfg == nil {
			return ""
		}
		v, _ := cfg.Get(alias, k)
		return v
	}
	h := HostConfig{Alias: alias, HostName: get("HostName"), User: get("User"), ProxyJump: get("ProxyJump")}
	if h.HostName == "" {
		h.HostName = alias
	}
	h.Port, _ = strconv.Atoi(get("Port"))
	if h.Port == 0 {
		h.Port = 22
	}
	if h.User == "" {
		if u, err := user.Current(); err == nil {
			h.User = u.Username
		}
	}
	if cfg != nil {
		ids, _ := cfg.GetAll(alias, "IdentityFile")
		for _, id := range ids {
			h.IdentityFiles = append(h.IdentityFiles, expand(id))
		}
	}
	if strings.EqualFold(h.ProxyJump, "none") {
		h.ProxyJump = ""
	}
	return h
}

func loadConfig(path string) *ssh_config.Config {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	cfg, err := ssh_config.Decode(f)
	if err != nil {
		return nil
	}
	return cfg
}

// parseHop handles ProxyJump entries: an alias or [user@]host[:port].
func parseHop(hop string, cfg *ssh_config.Config) HostConfig {
	u, hostport, hasUser := strings.Cut(hop, "@")
	if !hasUser {
		hostport, u = hop, ""
	}
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	h := ResolveHost(host, cfg)
	if u != "" {
		h.User = u
	}
	if p, _ := strconv.Atoi(port); p != 0 {
		h.Port = p
	}
	return h
}

// defaults fills unset options. close releases what it opened (the agent
// connection) once the handshakes are done.
func (o *Options) defaults() (close func()) {
	close = func() {}
	if o.ConfigPath == "" {
		o.ConfigPath = filepath.Join(home(), ".ssh", "config")
	}
	if o.KnownHostsPath == "" {
		o.KnownHostsPath = filepath.Join(home(), ".ssh", "known_hosts")
	}
	if o.Timeout == 0 {
		o.Timeout = 10 * time.Second
	}
	if o.Agent == nil {
		if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
			if c, err := net.Dial("unix", sock); err == nil {
				o.Agent = agent.NewClient(c)
				close = func() { c.Close() }
			}
		}
	}
	return close
}

func authMethods(h HostConfig, ag agent.Agent) ([]ssh.AuthMethod, error) {
	var methods []ssh.AuthMethod
	if ag != nil {
		methods = append(methods, ssh.PublicKeysCallback(ag.Signers))
	}
	files := h.IdentityFiles
	explicit := len(files) > 0
	if !explicit || (len(files) == 1 && strings.HasSuffix(files[0], "/.ssh/identity")) {
		files = nil
		for _, n := range []string{"id_ed25519", "id_ecdsa", "id_rsa"} {
			files = append(files, filepath.Join(home(), ".ssh", n))
		}
		explicit = false
	}
	var signers []ssh.Signer
	var encrypted []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		s, err := ssh.ParsePrivateKey(b)
		var pp *ssh.PassphraseMissingError
		if errors.As(err, &pp) {
			encrypted = append(encrypted, f)
			continue
		}
		if err == nil {
			signers = append(signers, s)
		}
	}
	if len(signers) > 0 {
		methods = append(methods, ssh.PublicKeys(signers...))
	}
	if len(methods) == 0 {
		if len(encrypted) > 0 {
			return nil, fmt.Errorf("key %s is passphrase-protected and no ssh-agent is available; run ssh-add", encrypted[0])
		}
		return nil, fmt.Errorf("no ssh-agent and no usable identity files for %s", h.Alias)
	}
	return methods, nil
}

// knownAlgorithms lists the host key algorithms known_hosts has for addr,
// so the handshake asks for one we can verify: otherwise Go prefers ECDSA
// and a host recorded only by its ed25519 key looks like a mismatch.
func knownAlgorithms(cb ssh.HostKeyCallback, addr string) []string {
	_, probe, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil
	}
	pub, err := ssh.NewPublicKey(probe.Public())
	if err != nil {
		return nil
	}
	var ke *knownhosts.KeyError
	if !errors.As(cb(addr, &net.TCPAddr{IP: net.IPv4zero}, pub), &ke) {
		return nil
	}
	var algos []string
	seen := map[string]bool{}
	add := func(a ...string) {
		for _, x := range a {
			if !seen[x] {
				seen[x] = true
				algos = append(algos, x)
			}
		}
	}
	for _, k := range ke.Want {
		switch t := k.Key.Type(); t {
		case ssh.KeyAlgoRSA:
			add(ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA)
		default:
			add(t)
		}
	}
	return algos
}

func hostKeyCallback(path string) (verify, raw ssh.HostKeyCallback, err error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
			_ = os.WriteFile(path, nil, 0o600)
		}
	}
	cb, err := knownhosts.New(path)
	if err != nil {
		return nil, nil, fmt.Errorf("known_hosts: %w", err)
	}
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := cb(hostname, remote, key)
		var ke *knownhosts.KeyError
		if errors.As(err, &ke) {
			if len(ke.Want) == 0 {
				return &HostKeyUnknownError{Host: hostname, Fingerprint: ssh.FingerprintSHA256(key)}
			}
			return fmt.Errorf("HOST KEY MISMATCH for %s (got %s) — refusing to connect", hostname, ssh.FingerprintSHA256(key))
		}
		return err
	}, cb, nil
}

// Dial connects to alias, honouring ProxyJump chains.
func Dial(ctx context.Context, alias string, o Options) (*ssh.Client, error) {
	defer o.defaults()()
	cfg := loadConfig(o.ConfigPath)
	target := ResolveHost(alias, cfg)
	var chain []HostConfig
	if target.ProxyJump != "" {
		for _, hop := range strings.Split(target.ProxyJump, ",") {
			chain = append(chain, parseHop(strings.TrimSpace(hop), cfg))
		}
	}
	chain = append(chain, target)

	hkcb, raw, err := hostKeyCallback(o.KnownHostsPath)
	if err != nil {
		return nil, err
	}
	var client *ssh.Client
	var hops []*ssh.Client // jump hosts, closed with the final client
	closeHops := func() {
		for _, h := range hops {
			h.Close()
		}
	}
	for _, h := range chain {
		auth, err := authMethods(h, o.Agent)
		if err != nil {
			closeHops()
			return nil, err
		}
		addr := net.JoinHostPort(h.HostName, strconv.Itoa(h.Port))
		cc := &ssh.ClientConfig{User: h.User, Auth: auth, HostKeyCallback: hkcb, Timeout: o.Timeout,
			HostKeyAlgorithms: knownAlgorithms(raw, addr)}
		var conn net.Conn
		if client == nil {
			d := net.Dialer{Timeout: o.Timeout}
			conn, err = d.DialContext(ctx, "tcp", addr)
		} else {
			conn, err = client.DialContext(ctx, "tcp", addr)
		}
		if err != nil {
			closeHops()
			return nil, fmt.Errorf("ssh %s: %w", h.Alias, err)
		}
		c, chans, reqs, err := ssh.NewClientConn(conn, addr, cc)
		if err != nil {
			conn.Close()
			closeHops()
			var hk *HostKeyUnknownError
			if errors.As(err, &hk) {
				hk.Host = h.Alias
				return nil, hk
			}
			return nil, fmt.Errorf("ssh %s: %w", h.Alias, err)
		}
		if client != nil {
			hops = append(hops, client)
		}
		client = ssh.NewClient(c, chans, reqs)
	}
	if len(hops) > 0 {
		go func() { client.Wait(); closeHops() }()
	}
	go keepalive(client)
	return client, nil
}

func keepalive(c *ssh.Client) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for range t.C {
		if _, _, err := c.SendRequest("keepalive@openssh.com", true, nil); err != nil {
			return
		}
	}
}
