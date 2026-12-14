package rexcli

import (
	"runtime"
	"strings"
	"testing"
)

func TestSocket(t *testing.T) {
	t.Setenv("REXRESTORE_TRANSPORT", "")
	for server, want := range map[string]string{
		"unix:///tmp/rk/s.sock": "/tmp/rk/s.sock",
		"unix:///Users/me/Library/Application%20Support/rex/server.sock": "/Users/me/Library/Application Support/rex/server.sock",
		"unix://relative/s.sock": "", // a host part: not a path on this machine
		"unix:relative.sock":     "",
		"/tmp/rk/s.sock":         "/tmp/rk/s.sock", // rex takes a plain path as well
		"relative/s.sock":        "",
		"studio":                 "", // a host's label
		"example.com:7777":       "",
		"https://example.com":    "",
		"tcp://127.0.0.1:7777":   "",
	} {
		path, named := (&Client{Server: server}).Socket()
		if path != want || named != (want != "") {
			t.Errorf("Socket(%q) = %q, %v; want %q", server, path, named, want)
		}
	}

	// No server named: Rex's default socket, where rex-restore knows it.
	path, named := (&Client{}).Socket()
	if named {
		t.Error("the default socket counts as named")
	}
	if runtime.GOOS == "darwin" && !strings.HasSuffix(path, "/Library/Application Support/rex/server.sock") {
		t.Errorf("default socket = %q", path)
	}
	if runtime.GOOS != "darwin" && path != "" {
		t.Errorf("default socket = %q on %s, where it is not known", path, runtime.GOOS)
	}

	for _, v := range []string{"cli", "CLI"} {
		t.Setenv("REXRESTORE_TRANSPORT", v)
		if path, _ := (&Client{Server: "unix:///tmp/rk/s.sock"}).Socket(); path != "" {
			t.Errorf("REXRESTORE_TRANSPORT=%s still gives the socket", v)
		}
	}
}
