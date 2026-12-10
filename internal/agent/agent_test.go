// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SnowyFoxStudios/LoadWave/internal/worker"
)

func TestMain(m *testing.M) {
	// The agent spawns this test binary as its worker. Test flags always
	// begin with a dash, so this cannot be confused with `go test`.
	if len(os.Args) > 1 && os.Args[1] == "worker" {
		os.Exit(fakeWorker(os.Args[2:]))
	}
	os.Exit(m.Run())
}

// fakeWorker stands in for a real worker process. It ignores SIGINT on
// purpose, so the only way it can exit promptly is the stdin close — which is
// what proves the stop request works on Windows, where there is no SIGINT to
// fall back on.
func fakeWorker(args []string) int {
	if !slices.Contains(args, WorkerStopFlag) {
		return 3 // the agent forgot to ask for stdin-based stopping
	}
	signal.Ignore(os.Interrupt)

	ctx, cancel := context.WithCancel(context.Background())
	go worker.CancelOnEOF(os.Stdin, cancel)

	select {
	case <-ctx.Done():
		return 0
	case <-time.After(time.Minute):
		return 4 // never told to stop
	}
}

// syncBuffer is a log sink safe for the agent's concurrent goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestTerminateWorkersStopsThemThroughStdin(t *testing.T) {
	t.Parallel()

	var logs syncBuffer
	a, err := New(Config{
		NodeID:            "agent-under-test",
		CoordinatorTarget: "127.0.0.1:1", // never dialled: Run is not called
		Executable:        os.Args[0],
		SocketPath:        filepath.Join(t.TempDir(), "agent.sock"),
		Logger:            slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	for i := range 2 {
		if err := a.spawnWorker("run", i); err != nil {
			t.Fatalf("spawnWorker: %v", err)
		}
	}

	a.mu.Lock()
	procs := make([]*workerProc, 0, len(a.procs))
	for _, p := range a.procs {
		procs = append(procs, p)
	}
	a.mu.Unlock()

	started := time.Now()
	a.terminateWorkers()
	took := time.Since(started)

	// Before stdin-based stopping, Windows always waited the full
	// workerStopTimeout and then killed the worker.
	if took >= workerStopTimeout/3 {
		t.Errorf("terminateWorkers took %s; the workers were not stopped gracefully", took)
	}
	for _, p := range procs {
		if code := p.cmd.ProcessState.ExitCode(); code != 0 {
			t.Errorf("worker %s exited with %d, want 0 (a clean, requested exit)", p.id, code)
		}
	}
	for _, unwanted := range []string{"could not interrupt worker", "did not exit in time"} {
		if strings.Contains(logs.String(), unwanted) {
			t.Errorf("log contains %q:\n%s", unwanted, logs.String())
		}
	}
}
