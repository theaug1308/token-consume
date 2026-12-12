//go:build cli || !windows

package main

import (
	"errors"
	"io"
	"sync"
	"time"
)

// Bound memory and keep signal/drain handling independent of slow or blocked
// terminal/pipe writes. This writer is owned by runCLI and has one producer.
// A full queue or failed sink is an operational error and stops new dispatch.
// At exit we wait a bounded time for logs; saved runner artifacts are independent.
type cliOutput struct {
	target io.Writer
	queue  chan []byte
	done   chan struct{}
	mu     sync.Mutex
	err    error
}

func newCLIOutput(target io.Writer) *cliOutput {
	w := &cliOutput{target: target, queue: make(chan []byte, 1024), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		for data := range w.queue {
			if w.Err() != nil {
				continue
			}
			n, err := w.target.Write(data)
			if err != nil {
				w.fail(err)
			} else if n != len(data) {
				w.fail(io.ErrShortWrite)
			}
		}
	}()
	return w
}

func (w *cliOutput) Err() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

func (w *cliOutput) fail(err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err == nil {
		w.err = err
	}
}

func (w *cliOutput) Write(data []byte) (int, error) {
	if err := w.Err(); err != nil {
		return 0, err
	}
	copy := append([]byte(nil), data...)
	select {
	case w.queue <- copy:
		return len(data), nil
	default:
		w.fail(errors.New("log output is not keeping up"))
		return 0, w.Err()
	}
}

func (w *cliOutput) finish() error {
	close(w.queue)
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-w.done:
	case <-timer.C:
		w.fail(errors.New("log output is blocked"))
	}
	return w.Err()
}
