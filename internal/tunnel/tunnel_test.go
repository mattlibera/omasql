package tunnel

import (
	"bufio"
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestServePipesBothWays(t *testing.T) {
	// upstream: echoes each line upper-cased with a prefix
	up, _ := net.Listen("tcp", "127.0.0.1:0")
	defer up.Close()
	go func() {
		for {
			c, err := up.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					c.Write([]byte("echo:" + sc.Text() + "\n"))
				}
			}()
		}
	}()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	var mu sync.Mutex
	var dialErrs []error
	var fail atomic.Bool
	go func() {
		done <- Serve(ctx, ln, func(ctx context.Context) (net.Conn, error) {
			if fail.Load() {
				return nil, errors.New("upstream down")
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", up.Addr().String())
		}, func(err error) { mu.Lock(); dialErrs = append(dialErrs, err); mu.Unlock() })
	}()

	for i := 0; i < 2; i++ { // two independent clients
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		c.Write([]byte("hi\n"))
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		line, err := bufio.NewReader(c).ReadString('\n')
		if err != nil || line != "echo:hi\n" {
			t.Fatalf("%q %v", line, err)
		}
		c.Close()
	}

	fail.Store(true)
	c, _ := net.Dial("tcp", ln.Addr().String())
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Fatal("client should be closed when upstream dial fails")
	}
	c.Close()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve didn't stop")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(dialErrs) != 1 {
		t.Fatal(dialErrs)
	}
}
