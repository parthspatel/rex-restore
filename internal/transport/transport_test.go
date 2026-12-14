package transport

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"rex-restore/internal/rexcli"
)

func TestOpen(t *testing.T) {
	t.Setenv("REXRESTORE_TRANSPORT", "")
	// A short path: a unix socket's has room for about a hundred bytes.
	dir, err := os.MkdirTemp("/tmp", "rk-tr-")
	if err != nil {
		dir = t.TempDir()
	} else {
		t.Cleanup(func() { os.RemoveAll(dir) })
	}
	ctx := context.Background()

	// A named socket with nothing behind it: no server, and rex is not run
	// to find that out again.
	cli := &rexcli.Client{Bin: "/nonexistent/rex", Server: "unix://" + filepath.Join(dir, "none.sock"), Timeout: time.Second}
	if _, _, _, _, err := Open(ctx, cli, false); !errors.Is(err, ErrNoServer) {
		t.Errorf("missing named socket: err = %v", err)
	}

	// Not a local socket: the command.
	cli.Server = "studio"
	rex, kind, done, why, err := Open(ctx, cli, false)
	if err != nil || kind != CLI || rex != Rex(cli) || why != nil {
		t.Errorf("label: %v %q %v %v", rex, kind, why, err)
	}
	done()

	// The socket is asked not to be used.
	t.Setenv("REXRESTORE_TRANSPORT", "cli")
	cli.Server = "unix://" + filepath.Join(dir, "none.sock")
	if _, kind, _, _, err := Open(ctx, cli, false); err != nil || kind != CLI {
		t.Errorf("REXRESTORE_TRANSPORT=cli: %q %v", kind, err)
	}
	t.Setenv("REXRESTORE_TRANSPORT", "")

	// Something listens but is not Rex: the command, and the reason.
	path := filepath.Join(dir, "other.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n"))
			c.Close()
		}
	}()
	cli.Server = "unix://" + path
	rex, kind, _, why, err = Open(ctx, cli, false)
	if err != nil || kind != CLI || rex != Rex(cli) || why == nil {
		t.Errorf("not Rex: %q why=%v err=%v", kind, why, err)
	}

	// A cancelled context is reported as such, not as a missing server.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, _, _, err := Open(cctx, cli, false); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: err = %v", err)
	}
}
