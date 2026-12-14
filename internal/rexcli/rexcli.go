// Package rexcli calls the Rex server through the rex command-line tool.
//
// Every call passes --autostart=false: rex-restore must never start a server, since
// a server it started would be empty and could be mistaken for the user's own.
package rexcli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Client runs rex against one server.
type Client struct {
	Bin     string        // path of the rex binary
	Server  string        // value for -S; empty means rex's own default
	Timeout time.Duration // per call
}

// knownBins are places Rex keeps its CLI on macOS when it is not on PATH.
var knownBins = []string{
	"Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex",
	"/Applications/Rex.app/Contents/Helpers/Rex Server.rex/Contents/MacOS/rex",
}

// New resolves the rex binary and the server from the environment.
// REXRESTORE_REX and REXRESTORE_SERVER override what Rex itself sets in a pane.
func New() (*Client, error) {
	bin, err := resolveBin()
	if err != nil {
		return nil, err
	}
	server := os.Getenv("REXRESTORE_SERVER")
	if server == "" {
		server = os.Getenv("REX_SERVER")
	}
	return &Client{Bin: bin, Server: server, Timeout: 5 * time.Second}, nil
}

func resolveBin() (string, error) {
	var candidates []string
	if p := os.Getenv("REXRESTORE_REX"); p != "" {
		candidates = append(candidates, p)
	}
	if d := os.Getenv("REX_BIN_DIR"); d != "" {
		candidates = append(candidates, filepath.Join(d, "rex"))
	}
	if p, err := exec.LookPath("rex"); err == nil {
		candidates = append(candidates, p)
	}
	home, _ := os.UserHomeDir()
	for _, p := range knownBins {
		if !filepath.IsAbs(p) {
			p = filepath.Join(home, p)
		}
		candidates = append(candidates, p)
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", errors.New("rex binary not found; set REXRESTORE_REX")
}

// Socket returns the path of the unix socket the server listens on, for
// talking to it without the rex command, or "" when there is none to use:
// the server is not on a local socket, or REXRESTORE_TRANSPORT=cli asks for the
// command. named is false when the path is Rex's default and not one the
// environment gave: then a missing socket may only mean that this Rex keeps
// it somewhere else.
func (c *Client) Socket() (path string, named bool) {
	if strings.EqualFold(os.Getenv("REXRESTORE_TRANSPORT"), "cli") {
		return "", false
	}
	return c.SocketPath()
}

// SocketPath is Socket without regard to REXRESTORE_TRANSPORT: where the
// server's socket is, whether or not rex-restore talks over it.
func (c *Client) SocketPath() (path string, named bool) {
	if c.Server == "" {
		if runtime.GOOS != "darwin" {
			return "", false
		}
		home, err := os.UserHomeDir()
		if err != nil {
			return "", false
		}
		return filepath.Join(home, "Library/Application Support/rex/server.sock"), false
	}
	if filepath.IsAbs(c.Server) {
		return c.Server, true // rex takes a plain path for a unix socket too
	}
	u, err := url.Parse(c.Server)
	if err != nil || u.Scheme != "unix" || u.Host != "" || !filepath.IsAbs(u.Path) {
		return "", false
	}
	return u.Path, true
}

// BlockCall calls a method of a block and decodes the JSON reply into out.
func (c *Client) BlockCall(ctx context.Context, block, method string, args, out any) error {
	body, err := json.Marshal(args)
	if err != nil {
		return err
	}
	return c.run(ctx, out, "block", "call", "-b", block, method, string(body))
}

func (c *Client) run(ctx context.Context, out any, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	full := []string{"--autostart=false", "--timeout", c.Timeout.String()}
	if c.Server != "" {
		full = append(full, "-S", c.Server)
	}
	full = append(full, args...)
	cmd := exec.CommandContext(ctx, c.Bin, full...)
	// The block and server are passed explicitly; do not let rex pick them up
	// from a pane's environment.
	cmd.Env = withoutEnv(os.Environ(), "REX_BLOCK", "REX_SERVER", "REX_SESSION")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return fmt.Errorf("rex %s: %w: %s", strings.Join(args[:min(3, len(args))], " "), err, msg)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(stdout.Bytes(), out); err != nil {
		return fmt.Errorf("rex %s: unexpected reply: %w", strings.Join(args[:min(3, len(args))], " "), err)
	}
	return nil
}

func withoutEnv(env []string, names ...string) []string {
	out := env[:0:0]
next:
	for _, kv := range env {
		for _, n := range names {
			if strings.HasPrefix(kv, n+"=") {
				continue next
			}
		}
		out = append(out, kv)
	}
	return out
}

// JSON runs a rex command that prints JSON and decodes it into out.
func (c *Client) JSON(ctx context.Context, out any, args ...string) error {
	return c.run(ctx, out, args...)
}

// Events starts "rex events --all --json" and sends each line to the returned
// channel, which closes when the stream ends: the server stopped, or ctx was
// cancelled. rex only stops on an interrupt, so that is what cancel sends.
func (c *Client) Events(ctx context.Context) (<-chan []byte, error) {
	args := []string{"--autostart=false"}
	if c.Server != "" {
		args = append(args, "-S", c.Server)
	}
	args = append(args, "events", "--all", "--json")
	cmd := exec.CommandContext(ctx, c.Bin, args...)
	cmd.Env = withoutEnv(os.Environ(), "REX_BLOCK", "REX_SERVER", "REX_SESSION")
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 2 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ch := make(chan []byte, 256)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := append([]byte(nil), sc.Bytes()...)
			select {
			case ch <- line:
			case <-ctx.Done():
			}
		}
		// The scanner stops early on a read error or an oversized line. The
		// child is still running then; stop it, or Wait blocks for ever and
		// the caller never learns the stream is dead.
		if sc.Err() != nil && cmd.Process != nil {
			_ = cmd.Process.Signal(os.Interrupt)
		}
		_ = cmd.Wait()
	}()
	return ch, nil
}
