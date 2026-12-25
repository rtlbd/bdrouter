package mockupstream

import (
	"context"
	"io"
	"net"
	"sync"
	"time"
)

const dialTimeout = 5 * time.Second

// Forward accepts TCP connections on ln and connects each one to target until
// ctx ends. The contract-test stack uses it to reach containers on a network
// without egress. The target is resolved and dialled for every connection, so it
// may start later than the forwarder and may be restarted.
//
// The end of either direction is passed on as such, and a failure of either
// direction closes both. A client that goes away therefore looks to the target
// as it would without the forwarder.
func Forward(ctx context.Context, ln net.Listener, target string) error {
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	var active sync.WaitGroup
	defer active.Wait()
	for {
		client, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		active.Go(func() { forwardConn(ctx, client, target) })
	}
}

func forwardConn(ctx context.Context, client net.Conn, target string) {
	defer func() { _ = client.Close() }()
	dialer := net.Dialer{Timeout: dialTimeout}
	upstream, err := dialer.DialContext(ctx, "tcp", target)
	if err != nil {
		return // The client sees its connection closed.
	}
	defer func() { _ = upstream.Close() }()
	closeBoth := func() {
		_ = client.Close()
		_ = upstream.Close()
	}
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()

	pipe := func(dst, src net.Conn) {
		if _, err := io.Copy(dst, src); err != nil {
			closeBoth()
			return
		}
		if half, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		}
	}
	var both sync.WaitGroup
	both.Go(func() { pipe(upstream, client) })
	both.Go(func() { pipe(client, upstream) })
	both.Wait()
}
