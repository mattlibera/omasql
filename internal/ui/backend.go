package ui

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/crypto/ssh"

	"omasql/internal/config"
	"omasql/internal/db"
	"omasql/internal/docker"
	"omasql/internal/secrets"
	"omasql/internal/sshx"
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
	Structure(ctx context.Context, database, table string) (*db.Structure, error)
	Processes(ctx context.Context) (db.Result, error)
	Kill(ctx context.Context, id int64, connection bool) error
	Close() error
}

type Backend interface {
	Connections() ([]config.Connection, error)
	Password(ctx context.Context, c config.Connection) (string, error)
	SavePassword(id, pw string) error
	Connect(ctx context.Context, c config.Connection, password string) (Session, error)
	StartContainer(ctx context.Context, id string) error
	ConnectionsPath() string
	EnsureConnectionsFile() error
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

func (b *realBackend) StartContainer(ctx context.Context, id string) error {
	if b.docker == nil {
		return errors.New("docker is not available")
	}
	return b.docker.Start(ctx, id)
}
