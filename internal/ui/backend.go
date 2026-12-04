package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/mattlibera/omasql/internal/config"
	"github.com/mattlibera/omasql/internal/db"
	"github.com/mattlibera/omasql/internal/docker"
	"github.com/mattlibera/omasql/internal/secrets"
	"github.com/mattlibera/omasql/internal/sshx"
)

// Session is the slice of *db.Session the UI uses, so tests can fake it.
type Session interface {
	Info() db.Info
	Databases(ctx context.Context) ([]string, error)
	Tables(ctx context.Context, database string) ([]db.Table, error)
	Columns(ctx context.Context, database, table string) ([]db.Column, error)
	FetchPage(ctx context.Context, r db.PageRequest) (db.Page, error)
	Run(ctx context.Context, stmt string) (db.Result, error)
	RunAll(ctx context.Context, src string) ([]db.Result, error)
	SchemaColumns(ctx context.Context, database string) (map[string][]string, error)
	Log() []db.LogEntry
	ApplyChanges(ctx context.Context, stmts []db.Statement) error
	ApplyInEditor(ctx context.Context, stmts []db.Statement, join bool) error
	ResultColumns(ctx context.Context, database, table string, qualified bool) ([]db.Column, error)
	Structure(ctx context.Context, database, table string) (*db.Structure, error)
	ReferencedBy(ctx context.Context, database, table string) ([]db.Reference, error)
	Processes(ctx context.Context) (db.Result, error)
	Kill(ctx context.Context, id int64, connection bool) error
	Close() error
	// Release closes the session but leaves its transport to a successor.
	Release() error
	// Use sets the database (schema on Postgres) editor queries run in.
	Use(database string)
	// Stream runs stmt and hands every row to sink (exports).
	Stream(ctx context.Context, stmt string, sink db.RowSink) (db.Result, error)
	// The editor connection's transaction (manual commit).
	SetManualCommit(on bool)
	Tx() db.TxState
	Commit(ctx context.Context) (rolledBack bool, err error)
	Rollback(ctx context.Context) error
	TxAlive(ctx context.Context) error
}

type Backend interface {
	Connections() ([]config.Connection, error)
	Password(ctx context.Context, c config.Connection) (string, error)
	SavePassword(id, pw string) error
	Connect(ctx context.Context, c config.Connection, password string) (Session, error)
	StartContainer(ctx context.Context, id string) error
	ConnectionsPath() string
	EnsureConnectionsFile() error
	// Discover lists running MySQL containers not covered by saved connections.
	Discover(ctx context.Context, saved []config.Connection) ([]config.Connection, error)
	SaveConnection(c config.Connection) error
	// SetReadOnly returns a successor of s on the same transport with
	// server-side read-only switched.
	SetReadOnly(ctx context.Context, s Session, ro bool) (Session, error)
}

type realBackend struct {
	store  secrets.Store
	docker *docker.Client
}

func NewRealBackend() Backend {
	b := &realBackend{store: secrets.Keyring()}
	if c, err := docker.NewClient(); err == nil {
		b.docker = c
	}
	return b
}

func (b *realBackend) ConnectionsPath() string { return config.ConnectionsPath() }

func (b *realBackend) Connections() ([]config.Connection, error) {
	return config.LoadConnections(config.ConnectionsPath())
}

func (b *realBackend) EnsureConnectionsFile() error {
	p := config.ConnectionsPath()
	if _, err := os.Stat(p); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(config.ExampleFile), 0o600)
}

func (b *realBackend) Password(ctx context.Context, c config.Connection) (string, error) {
	return secrets.Resolve(ctx, c, b.store)
}

func (b *realBackend) SavePassword(id, pw string) error { return b.store.Set(id, pw) }

func (b *realBackend) deps() db.Deps {
	d := db.Deps{SSHDial: func(ctx context.Context, alias string) (*ssh.Client, error) {
		return sshx.Dial(ctx, alias, sshx.Options{})
	}}
	if b.docker != nil {
		d.Docker = b.docker
	}
	return d
}

// ResolveTarget resolves c's transport (docker, ssh, …) without connecting.
func ResolveTarget(ctx context.Context, c config.Connection) (db.Target, error) {
	b := NewRealBackend().(*realBackend)
	return db.ResolveTarget(ctx, c, b.deps())
}

func (b *realBackend) Connect(ctx context.Context, c config.Connection, pw string) (Session, error) {
	t, err := db.ResolveTarget(ctx, c, b.deps())
	if err != nil {
		return nil, err
	}
	s, err := db.Open(ctx, c, pw, t)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (b *realBackend) SetReadOnly(ctx context.Context, s Session, ro bool) (Session, error) {
	ds, ok := s.(*db.Session)
	if !ok {
		return nil, errors.New("unsupported session")
	}
	return ds.WithReadOnly(ctx, ro)
}

func (b *realBackend) StartContainer(ctx context.Context, id string) error {
	if b.docker == nil {
		return errors.New("docker is not available")
	}
	return b.docker.Start(ctx, id)
}

var unsafeID = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

func (b *realBackend) Discover(ctx context.Context, saved []config.Connection) ([]config.Connection, error) {
	var out []config.Connection
	if b.docker != nil {
		// No daemon or no permission: just show nothing.
		if found, err := b.docker.Discover(ctx); err == nil {
			out = discovered(found, saved)
		}
	}
	cnf, _ := config.ParseMyCnf(config.MyCnfPath())
	return append(out, uncovered(cnf, saved)...), nil
}

// uncovered drops imported connections that a saved one already reaches
// (same endpoint and user).
func uncovered(imported, saved []config.Connection) []config.Connection {
	key := func(c config.Connection) string {
		if c.Transport == config.Socket {
			return "sock " + c.Socket + " " + c.User
		}
		return fmt.Sprintf("tcp %s:%d %s", c.Host, c.Port, c.User)
	}
	have := map[string]bool{}
	for _, c := range saved {
		have[key(c)] = true
		have[c.ID] = true
	}
	var out []config.Connection
	for _, c := range imported {
		if !have[key(c)] && !have[c.ID] {
			out = append(out, c)
		}
	}
	return out
}

// discovered turns containers into ephemeral connections, skipping any a
// saved docker connection already resolves to.
func discovered(found []docker.Container, saved []config.Connection) []config.Connection {
	covered := map[string]bool{}
	local := map[string]bool{"127.0.0.1": true, "localhost": true, "::1": true, "": true}
	for _, c := range saved {
		switch {
		case c.Transport == config.Docker && c.Docker != nil:
			if ct, err := docker.Find(found, *c.Docker); err == nil {
				covered[ct.ID] = true
			}
		case c.Transport == config.TCP && local[c.Host]:
			// a saved tcp connection to the container's published port
			for _, ct := range found {
				for _, p := range ct.Ports {
					if p.ContainerPort == docker.ServerPort(docker.Engine(ct.Image)) && p.HostPort == c.Port {
						covered[ct.ID] = true
					}
				}
			}
		}
	}
	var out []config.Connection
	for _, ct := range found {
		if covered[ct.ID] {
			continue
		}
		cr := ct.Credentials()
		opts := &config.DockerOpts{Container: ct.Name}
		id := ct.Name
		if p, s := ct.Labels["com.docker.compose.project"], ct.Labels["com.docker.compose.service"]; p != "" && s != "" {
			opts = &config.DockerOpts{ComposeProject: p, Service: s}
			id = p + "-" + s
		}
		engine := docker.Engine(ct.Image)
		c := config.Connection{
			ID: unsafeID.ReplaceAllString(id, "-"), Name: ct.Name, Group: "Docker", Env: "local", Engine: engine,
			Transport: config.Docker, Port: docker.ServerPort(engine), SSL: "preferred", User: cr.User, Database: cr.Database,
			Docker: opts, Ephemeral: true, Password: "prompt", SavePassword: "prompt",
		}
		if cr.PasswordKnown {
			c.Password, c.Secret = "inline", cr.Password
			c.SavePassword = "none"
			if cr.PasswordVar != "" {
				c.SavePassword = "cmd:docker exec " + ct.Name + " printenv " + cr.PasswordVar
			}
		}
		out = append(out, c)
	}
	return out
}

func (b *realBackend) SaveConnection(c config.Connection) error {
	c = SavableConnection(c)
	if err := config.AppendConnection(config.ConnectionsPath(), c, c.SavePassword); err != nil {
		return err
	}
	if c.SavePassword == "keyring" && c.Secret != "" {
		return b.store.Set(c.ID, c.Secret)
	}
	return nil
}

// SavableConnection tidies an ephemeral connection's id and name for saving.
func SavableConnection(c config.Connection) config.Connection {
	if id, ok := strings.CutPrefix(c.ID, "url:"); ok {
		c.ID = strings.Trim(unsafeID.ReplaceAllString(id, "-"), "-")
	}
	if id, ok := strings.CutPrefix(c.ID, "project:"); ok {
		c.ID = unsafeID.ReplaceAllString(id, "-")
		c.Name = strings.TrimSuffix(c.Name, " (.env)")
		c.Group = ""
	}
	return c
}

// DockerContainers lists running containers (for project detection); nil
// when Docker isn't available.
func (b *realBackend) DockerContainers(ctx context.Context) []docker.Container {
	if b.docker == nil {
		return nil
	}
	list, err := b.docker.List(ctx)
	if err != nil {
		return nil
	}
	var out []docker.Container
	for _, ct := range list {
		if ct.State == "running" {
			out = append(out, ct)
		}
	}
	return out
}
