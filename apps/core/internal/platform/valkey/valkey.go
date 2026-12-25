// Package valkey connects a Core process to Valkey. It is the only package that imports the
// client library.
//
// Valkey holds counters, leases and sealed cache entries. It is never the source of an
// identity or of an amount, and every caller has a plan for its absence (docs/SECURITY.md,
// section 9.3).
package valkey

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	library "github.com/valkey-io/valkey-go"

	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
)

// Client sends commands. It may be used by several goroutines.
type Client = library.Client

// Script is a Lua script. Every change of more than one step is a script, so that it is atomic.
type Script = library.Lua

// NewScript prepares a script.
func NewScript(text string) *Script { return library.NewLuaScript(text) }

// IsMissing reports whether an error means that the key does not exist.
func IsMissing(err error) bool { return library.IsValkeyNil(err) }

// Timeout is what one command may take. A caller waits this long at most before it goes on
// without Valkey.
const Timeout = 100 * time.Millisecond

// Open prepares the connections. It succeeds while Valkey is away: the client connects with a
// later command. Only an address that is no address is an error.
//
// The user that the URL names needs a few connection commands besides those of the callers:
// HELLO, CLIENT SETINFO, CLIENT SETNAME and PING.
func Open(address config.Secret, process string) (Client, error) {
	options, err := library.ParseURL(address.Reveal())
	if err != nil {
		return nil, errors.New("the address of Valkey is not valid") // the error may quote the password
	}
	options.ClientName = "bdrouter-" + process
	options.Dialer = net.Dialer{Timeout: Timeout, KeepAlive: 15 * time.Second}
	options.ConnWriteTimeout = time.Second
	options.ForceSingleClient = true // no cluster, and a client even when the first connection fails
	options.DisableCache = true      // no copy of an entry in the process: it would survive an invalidation
	options.DisableRetry = true      // the caller's plan is quicker than a second attempt
	client, err := library.NewClient(options)
	if client == nil {
		return nil, fmt.Errorf("open Valkey: %w", err)
	}
	return client, nil
}

// Ping asks for a sign of life. The absence of Valkey never makes a process unready: its work
// goes on without it.
func Ping(ctx context.Context, c Client) error {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	return c.Do(ctx, c.B().Ping().Build()).Error()
}
