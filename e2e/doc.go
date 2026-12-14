// Package e2e holds the end-to-end crash tests. They start a throwaway Rex
// server in /tmp, run panes with the rex-restore hook, kill the server and check
// what comes back. They never talk to the server you are working in.
//
// Run them with:
//
//	go test -tags e2e ./e2e -count=1
//
// They are skipped when no rex binary is found. REXRESTORE_E2E_REX names the rex
// binary, REXRESTORE_E2E_BIN a prebuilt rex-restore, and REXRESTORE_E2E_KEEP=1 keeps
// the work directory for inspection.
package e2e
