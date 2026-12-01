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

	"omasql/internal/config"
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
