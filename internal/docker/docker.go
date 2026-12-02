// Package docker resolves MySQL containers via the Docker Engine API over its
// unix socket. It deliberately avoids the Docker SDK.
package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mattlibera/omasql/internal/config"
)

var (
	ErrNotFound  = errors.New("container not found")
	ErrAmbiguous = errors.New("more than one container matches")
	ErrStopped   = errors.New("container is not running")
)

type StoppedError struct{ ID, Name string }

func (e *StoppedError) Error() string { return fmt.Sprintf("container %s is not running", e.Name) }
func (e *StoppedError) Unwrap() error { return ErrStopped }

type PortBinding struct {
	ContainerPort int
	HostIP        string
	HostPort      int
}

type Container struct {
	ID, Name, Image, State string
	Labels                 map[string]string
	Env                    []string
	IP                     string
	Ports                  []PortBinding
}

type Client struct {
	http *http.Client
}

// NewClient talks to $DOCKER_HOST (unix:// only) or /var/run/docker.sock.
func NewClient() (*Client, error) {
	sock := "/var/run/docker.sock"
	if h := os.Getenv("DOCKER_HOST"); h != "" {
		if !strings.HasPrefix(h, "unix://") {
			return nil, fmt.Errorf("DOCKER_HOST %q: only unix:// sockets are supported", h)
		}
		sock = strings.TrimPrefix(h, "unix://")
	}
	return NewClientSocket(sock), nil
}

func NewClientSocket(sock string) *Client {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", sock)
	}}
	return &Client{http: &http.Client{Transport: tr, Timeout: 10 * time.Second}}
}

func (c *Client) do(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, nil)
	if err != nil {
		return err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("docker: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotModified {
		return nil
	}
	if res.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		var m struct{ Message string }
		if json.Unmarshal(body, &m) == nil && m.Message != "" {
			return fmt.Errorf("docker: %s", m.Message)
		}
		return fmt.Errorf("docker: %s %s: %s", method, path, res.Status)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

type listItem struct {
	ID     string `json:"Id"`
	Names  []string
	Image  string
	State  string
	Labels map[string]string
}

// List returns all containers (running or not). Env, IP and ports are not
// filled; use Inspect for those.
func (c *Client) List(ctx context.Context) ([]Container, error) {
	var items []listItem
	if err := c.do(ctx, "GET", "/containers/json?all=1", &items); err != nil {
		return nil, err
	}
	out := make([]Container, 0, len(items))
	for _, it := range items {
		name := ""
		if len(it.Names) > 0 {
			name = strings.TrimPrefix(it.Names[0], "/")
		}
		out = append(out, Container{ID: it.ID, Name: name, Image: it.Image, State: it.State, Labels: it.Labels})
	}
	return out, nil
}

type inspectResp struct {
	ID     string `json:"Id"`
	Name   string
	Config struct {
		Image  string
		Env    []string
		Labels map[string]string
	}
	State struct {
		Status string
	}
	NetworkSettings struct {
		Ports    map[string][]struct{ HostIp, HostPort string }
		Networks map[string]struct{ IPAddress string }
	}
}

func (c *Client) Inspect(ctx context.Context, id string) (Container, error) {
	var r inspectResp
	if err := c.do(ctx, "GET", "/containers/"+url.PathEscape(id)+"/json", &r); err != nil {
		return Container{}, err
	}
	ct := Container{
		ID: r.ID, Name: strings.TrimPrefix(r.Name, "/"), Image: r.Config.Image,
		State: r.State.Status, Labels: r.Config.Labels, Env: r.Config.Env,
	}
	// Stable network choice: alphabetical first with an IP.
	nets := make([]string, 0, len(r.NetworkSettings.Networks))
	for n := range r.NetworkSettings.Networks {
		nets = append(nets, n)
	}
	sort.Strings(nets)
	for _, n := range nets {
		if ip := r.NetworkSettings.Networks[n].IPAddress; ip != "" {
			ct.IP = ip
			break
		}
	}
	for spec, binds := range r.NetworkSettings.Ports {
		port, proto, _ := strings.Cut(spec, "/")
		if proto != "tcp" {
			continue
		}
		cp, _ := strconv.Atoi(port)
		for _, bd := range binds {
			hp, _ := strconv.Atoi(bd.HostPort)
			ct.Ports = append(ct.Ports, PortBinding{ContainerPort: cp, HostIP: bd.HostIp, HostPort: hp})
		}
	}
	return ct, nil
}

func (c *Client) Start(ctx context.Context, id string) error {
	return c.do(ctx, "POST", "/containers/"+url.PathEscape(id)+"/start", nil)
}

// Find picks the container matching o. Lookup is by name or compose labels,
// never by a stored ID, so recreated containers are still found.
func Find(cs []Container, o config.DockerOpts) (Container, error) {
	var matches []Container
	for _, c := range cs {
		if o.Container != "" {
			if c.Name == o.Container {
				matches = append(matches, c)
			}
			continue
		}
		if c.Labels["com.docker.compose.project"] == o.ComposeProject && c.Labels["com.docker.compose.service"] == o.Service {
			matches = append(matches, c)
		}
	}
	// Prefer running containers when several match (e.g. scaled services).
	if len(matches) > 1 {
		var running []Container
		for _, m := range matches {
			if m.State == "running" {
				running = append(running, m)
			}
		}
		if len(running) == 1 {
			return running[0], nil
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		if o.Container != "" {
			return Container{}, fmt.Errorf("%w: no container named %q", ErrNotFound, o.Container)
		}
		return Container{}, fmt.Errorf("%w: no container for compose project %q service %q", ErrNotFound, o.ComposeProject, o.Service)
	}
	names := make([]string, len(matches))
	for i, m := range matches {
		names[i] = m.Name
	}
	return Container{}, fmt.Errorf("%w: %s", ErrAmbiguous, strings.Join(names, ", "))
}

// Addr returns where to reach MySQL inside ct from the host.
func Addr(ct Container) (string, error) { return AddrPort(ct, 3306) }

// AddrPort is Addr for a server listening on port inside the container.
func AddrPort(ct Container, port int) (string, error) {
	if ct.State != "running" {
		return "", &StoppedError{ID: ct.ID, Name: ct.Name}
	}
	for _, p := range ct.Ports {
		if p.ContainerPort == port && p.HostPort != 0 {
			host := p.HostIP
			if host == "" || host == "0.0.0.0" || host == "::" {
				host = "127.0.0.1"
			}
			return net.JoinHostPort(host, strconv.Itoa(p.HostPort)), nil
		}
	}
	if ct.IP == "" {
		return "", fmt.Errorf("container %s has no published %d port and no bridge IP", ct.Name, port)
	}
	return net.JoinHostPort(ct.IP, strconv.Itoa(port)), nil
}
