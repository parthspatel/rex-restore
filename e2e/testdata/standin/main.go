// A stand-in for an agent such as Codex, for the end-to-end tests: a native
// program that reports itself to the terminal through "rex-restore report", the
// way the real agent's SessionStart hook would, and then stays in the
// foreground.
//
//	codex                 start a session
//	codex resume ID       continue session ID
package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
)

func main() {
	id := os.Getenv("E2E_SESSION")
	if len(os.Args) == 3 && os.Args[1] == "resume" {
		id = os.Args[2]
	}
	log, err := os.OpenFile(os.Getenv("E2E_DIR")+"/agent.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Fprintln(log, strings.Join(append([]string{"codex"}, os.Args[1:]...), " "))
	log.Close()

	// The hook: a child process that gets the session on standard input.
	hook := exec.Command(os.Getenv("REXRESTORE_BIN"), "report", "--agent", "codex")
	hook.Stdin = strings.NewReader(fmt.Sprintf(`{"session_id": %q, "hook_event_name": "SessionStart"}`, id))
	if out, err := hook.CombinedOutput(); err != nil {
		fmt.Printf("STANDIN HOOK FAILED: %v: %s\n", err, out)
	}
	fmt.Printf("STANDIN READY %s\n", id)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	<-stop
}
