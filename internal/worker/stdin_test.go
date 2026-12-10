// Copyright the LoadWave Authors.
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestCancelOnEOFWaitsForTheClose(t *testing.T) {
	t.Parallel()

	r, w := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go CancelOnEOF(r, cancel)

	// Data on the pipe is not a stop request; only closing it is.
	if _, err := w.Write([]byte("noise\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	select {
	case <-ctx.Done():
		t.Fatal("cancelled before stdin was closed")
	case <-time.After(50 * time.Millisecond):
	}

	_ = w.Close()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("closing stdin did not cancel the worker")
	}
}

func TestCancelOnEOFTreatsAReadErrorAsAStop(t *testing.T) {
	t.Parallel()

	// A broken pipe — the agent crashing — must stop the worker too, rather
	// than leaving it running with nobody to supervise it.
	r, w := io.Pipe()
	_ = w.CloseWithError(errors.New("agent went away"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	CancelOnEOF(r, cancel)

	if ctx.Err() == nil {
		t.Fatal("a read error did not cancel the worker")
	}
}
