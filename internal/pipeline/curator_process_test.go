package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"recordingmcp/internal/memorylink"
	"recordingmcp/internal/worker"
)

// The regressions pin how runCurator reaps the curator process tree: the
// handler runs `sh -c`, so the command's children are grandchildren from Go's
// view — killed by nothing and holding the inherited output pipes. The helpers
// re-exec the test binary as that grandchild (the TestCurateHelperBumpVersion
// pattern).

// grandchildHandshakeLimit is how long a test waits for the grandchild's
// readiness handshake. It must stay comfortably below every handler timeout
// used in these tests, so a grandchild is guaranteed to exist when the run
// ends.
const grandchildHandshakeLimit = 2500 * time.Millisecond

// TestCurateHelperCuratorChild is a subprocess target, not a regular test: the
// process-tree regressions run it as the curator command's grandchild. Mode
// "heartbeat" handshakes its PID, then heartbeats a marker file and the
// inherited output pipe for two minutes; mode "quick" prints one line and
// exits.
func TestCurateHelperCuratorChild(t *testing.T) {
	if os.Getenv("GO_WANT_CURATE_CHILD") != "1" {
		t.Skip("curate child helper subprocess")
	}
	ready := os.Getenv("CURATE_CHILD_READY")
	if ready == "" {
		t.Fatal("helper: CURATE_CHILD_READY is required")
	}
	// Handshake first: the parent kills whatever this PID names in its
	// cleanup, so a grandchild the handler failed to reap never outlives the
	// test run.
	if err := os.WriteFile(ready, []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatalf("helper: write ready handshake: %v", err)
	}
	switch mode := os.Getenv("CURATE_CHILD_MODE"); mode {
	case "quick":
		fmt.Println("grandchild-output")
	case "heartbeat":
		heart := os.Getenv("CURATE_CHILD_HEARTBEAT")
		if heart == "" {
			t.Fatal("helper: CURATE_CHILD_HEARTBEAT is required in heartbeat mode")
		}
		deadline := time.Now().Add(2 * time.Minute)
		for i := 0; time.Now().Before(deadline); i++ {
			f, err := os.OpenFile(heart, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
			if err != nil {
				t.Fatalf("helper: open heartbeat: %v", err)
			}
			if _, err := fmt.Fprintf(f, "%d beat %d\n", os.Getpid(), i); err != nil {
				f.Close()
				t.Fatalf("helper: write heartbeat: %v", err)
			}
			if err := f.Close(); err != nil {
				t.Fatalf("helper: close heartbeat: %v", err)
			}
			// The print keeps a live writer on the inherited output pipe:
			// exactly the condition that makes cmd.Wait wait past the run's
			// end for a process the shell no longer tracks.
			fmt.Println("grandchild beat", i)
			time.Sleep(20 * time.Millisecond)
		}
	default:
		t.Fatalf("helper: unknown CURATE_CHILD_MODE %q", mode)
	}
}

// waitCuratorHandshake polls for the grandchild's readiness handshake and
// returns the PID it carries.
func waitCuratorHandshake(t *testing.T, path string, limit time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		data, err := os.ReadFile(path)
		if err == nil && len(data) > 0 {
			pid, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
			if convErr != nil {
				t.Fatalf("unreadable grandchild handshake %q: %v", string(data), convErr)
			}
			return pid
		}
		if time.Now().After(deadline) {
			t.Fatalf("grandchild handshake file %s never appeared (last read err %v)", path, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitForGrandchildHeartbeat waits until the grandchild's first heartbeat
// landed, so a prompt cancellation cannot kill it before it ever wrote its
// marker.
func waitForGrandchildHeartbeat(t *testing.T, heart string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		if _, err := os.Stat(heart); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("grandchild heartbeat file %s never appeared", heart)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// reapCuratorGrandchild is the orphan backstop: if the handler failed to reap
// the grandchild it deliberately spawned, cleanup kills it via the handshake
// PID so no marker writes or model calls survive the test.
func reapCuratorGrandchild(t *testing.T, ready, heart string) {
	t.Helper()
	data, err := os.ReadFile(ready)
	if err != nil {
		return // no handshake: the command never started a grandchild
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Errorf("unreadable grandchild handshake %q: %v", string(data), err)
		return
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return // already gone
	}
	_ = proc.Signal(os.Kill)
	// Heartbeat growth is the liveness signal: a killed process stops
	// appending immediately, while kill(pid, 0) keeps answering for a zombie
	// until it is reaped.
	growing := func() bool {
		first, err1 := os.Stat(heart)
		time.Sleep(120 * time.Millisecond)
		second, err2 := os.Stat(heart)
		return err1 == nil && err2 == nil && second.Size() > first.Size()
	}
	if !growing() {
		return // already reaped, or a quick-mode child that exited on its own
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_ = proc.Signal(os.Kill)
		time.Sleep(50 * time.Millisecond)
		if !growing() {
			return
		}
	}
	// One last window: the kill from the final iteration may have landed
	// right at the deadline.
	if growing() {
		t.Errorf("grandchild %d is still writing after the cleanup kill", pid)
	}
}

// assertGrandchildSilent proves the grandchild stopped writing once the
// handler returned: the heartbeat file must not grow while we watch it.
func assertGrandchildSilent(t *testing.T, heart string) {
	t.Helper()
	before, err := os.ReadFile(heart)
	if err != nil {
		t.Fatalf("grandchild never wrote its heartbeat marker: %v", err)
	}
	time.Sleep(400 * time.Millisecond)
	after, err := os.ReadFile(heart)
	if err != nil {
		t.Fatalf("read heartbeat marker: %v", err)
	}
	if len(after) != len(before) {
		t.Fatalf("grandchild kept writing after the handler returned: heartbeat grew %d -> %d bytes",
			len(before), len(after))
	}
}

// TestCurateHandlerTimeoutReapsGrandchildProcessTree pins process-tree reaping
// on the timeout path: after the run times out, the handler must return
// promptly and the grandchild must never write another marker.
func TestCurateHandlerTimeoutReapsGrandchildProcessTree(t *testing.T) {
	db, _ := openTestDBAndStore(t)
	seedConversationVersion(t, db, "conv:1", "auto-v1")

	dir := t.TempDir()
	ready := filepath.Join(dir, "grandchild-ready")
	heart := filepath.Join(dir, "grandchild-heartbeat")
	t.Setenv("GO_WANT_CURATE_CHILD", "1")
	t.Setenv("CURATE_CHILD_READY", ready)
	t.Setenv("CURATE_CHILD_HEARTBEAT", heart)
	t.Setenv("CURATE_CHILD_MODE", "heartbeat")

	handler := &CurateHandler{
		DB:      db,
		DBPath:  "/tmp/unused.db",
		Command: fmt.Sprintf("%q -test.run=TestCurateHelperCuratorChild & wait", os.Args[0]),
		Timeout: 3 * time.Second,
		Model:   "stub-curator",
	}
	t.Cleanup(func() { reapCuratorGrandchild(t, ready, heart) })

	job := claimCurateJob(t, db, "conv:1", "auto-v1", "timeout-reap")
	done := make(chan error, 1)
	go func() {
		_, err := handler.Execute(context.Background(), job)
		done <- err
	}()
	// The grandchild announces itself well before the 3s timeout expires, so a
	// grandchild existed when the run ended.
	waitCuratorHandshake(t, ready, grandchildHandshakeLimit)

	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("err = %v, want the curator timeout error", err)
		}
		if !strings.Contains(err.Error(), "grandchild beat") {
			t.Errorf("timeout error dropped captured output: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("handler did not return within 10s of its 3s timeout: it is waiting on output pipes a surviving grandchild keeps open")
	}
	assertGrandchildSilent(t, heart)
}

// TestCurateHandlerCancelReapsGrandchildProcessTree pins the same invariant on
// the cancellation path (worker shutdown or lost lease).
func TestCurateHandlerCancelReapsGrandchildProcessTree(t *testing.T) {
	db, _ := openTestDBAndStore(t)
	seedConversationVersion(t, db, "conv:1", "auto-v1")

	dir := t.TempDir()
	ready := filepath.Join(dir, "grandchild-ready")
	heart := filepath.Join(dir, "grandchild-heartbeat")
	t.Setenv("GO_WANT_CURATE_CHILD", "1")
	t.Setenv("CURATE_CHILD_READY", ready)
	t.Setenv("CURATE_CHILD_HEARTBEAT", heart)
	t.Setenv("CURATE_CHILD_MODE", "heartbeat")

	handler := &CurateHandler{
		DB:      db,
		DBPath:  "/tmp/unused.db",
		Command: fmt.Sprintf("%q -test.run=TestCurateHelperCuratorChild & wait", os.Args[0]),
		Model:   "stub-curator",
	}
	t.Cleanup(func() { reapCuratorGrandchild(t, ready, heart) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	job := claimCurateJob(t, db, "conv:1", "auto-v1", "cancel-reap")
	done := make(chan error, 1)
	go func() {
		_, err := handler.Execute(ctx, job)
		done <- err
	}()
	waitCuratorHandshake(t, ready, grandchildHandshakeLimit)
	waitForGrandchildHeartbeat(t, heart)
	cancel()

	select {
	case err := <-done:
		// runCurator maps any dead run context (timeout or cancellation) to
		// the timeout error; pinning that existing mapping only.
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("err = %v, want the run-context error", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("handler did not return within 10s of cancellation: it is waiting on output pipes a surviving grandchild keeps open")
	}
	assertGrandchildSilent(t, heart)
}

// TestCurateHandlerStillRunsCommandsWithGrandchildren pins the happy path the
// reaping work must not break: short-lived grandchildren still complete, and
// the whole tree's output still reaches the captured error output.
func TestCurateHandlerStillRunsCommandsWithGrandchildren(t *testing.T) {
	db, _ := openTestDBAndStore(t)
	// seedTwoTurns creates the conversation, its recording and the turns, so
	// the seeded evidence turn survives foreign-key enforcement.
	seedTwoTurns(t, db, "conv:1")
	if _, err := db.Exec(`UPDATE conversations SET annotation_version = 'auto-v1' WHERE id = 'conv:1'`); err != nil {
		t.Fatalf("set annotation version: %v", err)
	}
	seedTopic(t, db, "topic-1")
	seedTopic(t, db, "topic-2")

	dir := t.TempDir()
	ready := filepath.Join(dir, "grandchild-ready")
	t.Setenv("GO_WANT_CURATE_CHILD", "1")
	t.Setenv("CURATE_CHILD_READY", ready)
	t.Setenv("CURATE_CHILD_MODE", "quick")

	proposal := `{"proposals":[{"kind":"topic_link","from_topic_id":"topic-1","to_topic_id":"topic-2","relation":"same_topic","reason":"normal run with a child process","evidence_turn_ids":["t1"],"confidence":0.8}]}`
	handler := &CurateHandler{
		DB:     db,
		DBPath: "/tmp/unused.db",
		Command: fmt.Sprintf("%q -test.run=TestCurateHelperCuratorChild && printf '%%s' '%s' > \"$CONTEXT_PROPOSALS\"",
			os.Args[0], proposal),
		Model: "stub-curator",
	}
	t.Cleanup(func() { reapCuratorGrandchild(t, ready, "") })

	ref, err := handler.Execute(context.Background(), claimCurateJob(t, db, "conv:1", "auto-v1", "normal-children"))
	if !errors.Is(err, worker.ErrFinalized) {
		t.Fatalf("curate: %v", err)
	}
	if want := "curate:auto-v1+proposals:1+rejected:0+written:1"; ref != want {
		t.Fatalf("ref = %q, want %q", ref, want)
	}
	if links, err := memorylink.ListLinks(context.Background(), db, memorylink.LinkFilter{}); err != nil || len(links) != 1 {
		t.Fatalf("links = %+v, %v; want 1", links, err)
	}

	// The same grandchild must not disturb output capture on the failure
	// path: both the shell's and the grandchild's lines reach the error.
	failing := &CurateHandler{
		DB:      db,
		DBPath:  "/tmp/unused.db",
		Command: fmt.Sprintf("%q -test.run=TestCurateHelperCuratorChild; echo shell-side >&2; exit 7", os.Args[0]),
		Model:   "stub-curator",
	}
	_, err = failing.Execute(context.Background(), claimCurateJob(t, db, "conv:1", "auto-v1", "failing-children"))
	if err == nil || !strings.Contains(err.Error(), "curator command failed") {
		t.Fatalf("err = %v, want the command-failure error", err)
	}
	for _, want := range []string{"grandchild-output", "shell-side"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("failure error lost output %q: %v", want, err)
		}
	}
}
