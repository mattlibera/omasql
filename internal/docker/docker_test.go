package docker

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattlibera/omasql/internal/config"
)

func compose(id, state string) Container {
	return Container{ID: id, Name: "shop-mysql-1", State: state, Labels: map[string]string{
		"com.docker.compose.project": "shop", "com.docker.compose.service": "mysql"}}
}

func TestFind(t *testing.T) {
	cs := []Container{{ID: "a", Name: "db", State: "running"}, compose("old", "exited"), compose("new", "running")}
	if c, err := Find(cs, config.DockerOpts{Container: "db"}); err != nil || c.ID != "a" {
		t.Error("by name", err)
	}
	if c, err := Find(cs, config.DockerOpts{ComposeProject: "shop", Service: "mysql"}); err != nil || c.ID != "new" {
		t.Error("compose labels should prefer the running one", c.ID, err)
	}
	if _, err := Find(cs[1:2:2], config.DockerOpts{ComposeProject: "x", Service: "y"}); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), `"x"`) {
		t.Error("not found message", err)
	}
	two := []Container{compose("1", "running"), compose("2", "running")}
	if _, err := Find(two, config.DockerOpts{ComposeProject: "shop", Service: "mysql"}); !errors.Is(err, ErrAmbiguous) {
		t.Error("ambiguous", err)
	}
}

func TestAddr(t *testing.T) {
	cases := []struct {
		ct   Container
		want string
	}{
		{Container{State: "running", Ports: []PortBinding{{3306, "0.0.0.0", 33306}}}, "127.0.0.1:33306"},
		{Container{State: "running", Ports: []PortBinding{{3306, "127.0.0.2", 4000}}}, "127.0.0.2:4000"},
		{Container{State: "running", IP: "172.18.0.4"}, "172.18.0.4:3306"},
	}
	for _, c := range cases {
		if got, err := Addr(c.ct); got != c.want || err != nil {
			t.Errorf("got %s %v want %s", got, err, c.want)
		}
	}
	_, err := Addr(Container{ID: "abc", Name: "db", State: "exited"})
	var se *StoppedError
	if !errors.As(err, &se) || se.ID != "abc" {
		t.Error("stopped", err)
	}
}

func TestClientAgainstFakeSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/containers/json":
			w.Write([]byte(`[{"Id":"x","Names":["/db"],"Image":"mysql:8.4","State":"running","Labels":{}}]`))
		case "/containers/x/json":
			w.Write([]byte(`{"Id":"x","Name":"/db","Config":{"Image":"mysql:8.4","Env":["MYSQL_ROOT_PASSWORD=pw"]},
			  "State":{"Status":"running"},
			  "NetworkSettings":{"Ports":{"3306/tcp":[{"HostIp":"0.0.0.0","HostPort":"33306"}],"33060/tcp":null},
			  "Networks":{"bridge":{"IPAddress":"172.17.0.2"}}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	srv.Listener = ln
	srv.Start()
	defer srv.Close()

	c := NewClientSocket(sock)
	cs, err := c.List(context.Background())
	if err != nil || len(cs) != 1 || cs[0].Name != "db" {
		t.Fatal(cs, err)
	}
	ct, err := c.Inspect(context.Background(), "x")
	if err != nil {
		t.Fatal(err)
	}
	if ct.Env[0] != "MYSQL_ROOT_PASSWORD=pw" || ct.IP != "172.17.0.2" {
		t.Error(ct)
	}
	if a, _ := Addr(ct); a != "127.0.0.1:33306" {
		t.Error(a)
	}
}

func TestIsMySQLImage(t *testing.T) {
	for img, want := range map[string]bool{
		"mysql:8.0": true, "mariadb": true, "bitnami/mysql:8": true, "percona/percona-server:8.0": true,
		"library/mariadb@sha256:abc": true, "redis:7": false, "mysql-exporter:1": false, "getmeili/meilisearch": false,
	} {
		if IsMySQLImage(img) != want {
			t.Errorf("%s: want %v", img, want)
		}
	}
}

func TestCredentials(t *testing.T) {
	root := Container{Env: []string{"MYSQL_ROOT_PASSWORD=r00t", "MYSQL_DATABASE=homestead", "MYSQL_USER=sail", "MYSQL_PASSWORD=pw"}}
	if c := root.Credentials(); c.User != "root" || c.Password != "r00t" || c.Database != "homestead" || c.PasswordVar != "MYSQL_ROOT_PASSWORD" {
		t.Errorf("root: %+v", c)
	}
	app := Container{Env: []string{"MARIADB_USER=app", "MARIADB_PASSWORD=pw", "MARIADB_RANDOM_ROOT_PASSWORD=1"}}
	if c := app.Credentials(); c.User != "app" || c.Password != "pw" || !c.PasswordKnown {
		t.Errorf("app: %+v", c)
	}
	empty := Container{Env: []string{"MYSQL_ALLOW_EMPTY_PASSWORD=yes"}}
	if c := empty.Credentials(); c.User != "root" || !c.PasswordKnown || c.PasswordVar != "" {
		t.Errorf("empty: %+v", c)
	}
	secretFile := Container{Env: []string{"MYSQL_ROOT_PASSWORD_FILE=/run/secrets/db"}}
	if c := secretFile.Credentials(); c.PasswordKnown {
		t.Errorf("file secret should be unknown: %+v", c)
	}
}

func TestPostgresImagesAndCredentials(t *testing.T) {
	for img, want := range map[string]string{"postgres:17": "postgres", "postgis/postgis:16-3.4": "postgres", "timescale/timescaledb-ha:pg16": "postgres",
		"pgvector/pgvector:pg17": "postgres", "bitnami/postgresql": "postgres", "mysql:8": "mysql", "redis": "", "postgres-exporter": ""} {
		if got := Engine(img); got != want {
			t.Errorf("%s: %q", img, got)
		}
	}
	ct := Container{Image: "postgres:17", Env: []string{"POSTGRES_PASSWORD=pw", "POSTGRES_DB=app"}}
	c := ct.Credentials()
	if c.User != "postgres" || c.Database != "app" || c.Password != "pw" || c.PasswordVar != "POSTGRES_PASSWORD" {
		t.Fatalf("%+v", c)
	}
	ct = Container{Image: "postgres", Env: []string{"POSTGRES_USER=sail", "POSTGRES_HOST_AUTH_METHOD=trust"}}
	if c := ct.Credentials(); c.User != "sail" || c.Database != "sail" || !c.PasswordKnown || c.Password != "" {
		t.Fatalf("%+v", c)
	}
	running := Container{Name: "db", State: "running", Ports: []PortBinding{{ContainerPort: 5432, HostPort: 55432}}}
	if a, _ := AddrPort(running, 5432); a != "127.0.0.1:55432" {
		t.Fatal(a)
	}
}
