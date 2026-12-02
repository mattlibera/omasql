// Package tunnel exposes a resolved connection (docker, ssh, socket) on a
// local TCP port, and builds command lines for external MySQL clients that
// connect through it.
package tunnel

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
)

// Serve accepts connections on ln and pipes each to a fresh dial() until ctx
// is done. Per-connection dial errors go to onErr and don't stop the tunnel.
func Serve(ctx context.Context, ln net.Listener, dial func(context.Context) (net.Conn, error), onErr func(error)) error {
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		in, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer in.Close()
			out, err := dial(ctx)
			if err != nil {
				if onErr != nil {
					onErr(err)
				}
				return
			}
			defer out.Close()
			pipe(ctx, in, out)
		}()
	}
}

// pipe copies both ways until either side closes or ctx ends.
func pipe(ctx context.Context, a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		}
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	select {
	case <-done:
	case <-ctx.Done():
	}
	a.Close()
	b.Close()
	<-done
}
