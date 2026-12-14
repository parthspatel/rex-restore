// Package transport picks how rex-restore talks to the Rex server: over the
// server's unix socket when it has one, and through the rex command otherwise.
package transport

import (
	"context"
	"errors"
	"io/fs"

	"rex-restore/internal/rexcli"
	"rex-restore/internal/rexws"
)

// Rex is what rex-restore asks of the server, whichever way it is reached.
type Rex interface {
	JSON(ctx context.Context, out any, args ...string) error
	BlockCall(ctx context.Context, block, method string, args, out any) error
	Events(ctx context.Context) (<-chan []byte, error)
}

// Kinds of transport, for logs and doctor.
const (
	Socket = "socket"
	CLI    = "cli"
)

// ErrNoServer means the socket is known and nothing listens on it. The rex
// command would find the same; it is not run to learn it again.
var ErrNoServer = errors.New("no Rex server is running")

// Version is sent to the server as the client's version.
var Version = "0.2"

// Open returns a way to reach the server cli points at, its kind, and a
// function that ends it. The socket is used when the server listens on a
// local one and speaks the API revision rex-restore was written for; in every
// other case the rex command is, as before. why says what kept the socket
// from being used, and is empty when it is in use or was never an option.
func Open(ctx context.Context, cli *rexcli.Client, events bool) (rex Rex, kind string, done func(), why error, err error) {
	path, named := cli.Socket()
	if path == "" {
		return cli, CLI, func() {}, nil, nil
	}
	ws, werr := rexws.Open(ctx, path, rexws.Options{Name: "rex-restore", Version: Version, Events: events})
	switch {
	case werr == nil:
		return ws, Socket, func() { ws.Close() }, nil, nil
	case ctx.Err() != nil:
		return nil, "", nil, nil, ctx.Err()
	case rexws.NoServer(werr) && (named || !errors.Is(werr, fs.ErrNotExist)):
		return nil, "", nil, nil, ErrNoServer
	case rexws.NoServer(werr):
		// The default path, and no socket there: this Rex may keep its
		// socket elsewhere. The command knows.
		return cli, CLI, func() {}, nil, nil
	}
	return cli, CLI, func() {}, werr, nil
}
