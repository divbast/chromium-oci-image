// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package supervise is PID 1 around the app's Node, which it runs
// unchanged: it turns the engine's stop into the SIGTERM Node stops on,
// collects every process that ends in the container, and exits with the
// code Node's end means.
//
// An app need handle no signal itself, though the demo does. Node's
// default handler for SIGTERM and SIGINT exits at once, with 128 plus the
// signal's number, but not as PID 1, where the kernel drops a signal no
// handler takes: so Node runs as PID 1's child, and Run passes the stop
// on, to Node alone. An app whose Node starts processes of its own stops
// them itself, on that SIGTERM.
package supervise

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

// StopBound is how long Node has to end after the SIGTERM before Run
// kills it: under the engine's default stop timeout of 10 s, since the
// engine's own SIGKILL would leave Run nothing to say. The demo stops
// taking connections on SIGTERM and exits 0 once the ones it is answering
// are done; an app with no handler of its own, as Seerr, exits at once,
// on Node's default one. Over Seerr's acceptance suite's 20 stops a run,
// on arm64, PID 1 exited at most 0.4 s after the stop under Docker, and
// 0.9 s under rootless Podman, with the suite's other containers busy
// beside it. 5 s leaves room for a host five times slower than that, or
// an app's own shutdown, and 5 s for the engine under its default.
const StopBound = 5 * time.Second

// stopBound is StopBound, which the tests shorten.
var stopBound = StopBound

// killedCode is the exit status of a process ended by SIGKILL, as shells
// and engines write it: what Run returns when it had to kill Node.
const killedCode = 128 + int(syscall.SIGKILL)

// Run starts argv, with env, in a process group of its own, so that a
// signal from a terminal reaches PID 1 alone, and returns once the
// process has ended. On the first SIGTERM or SIGINT this process gets,
// or once ctx ends, it sends SIGTERM to the process, once. It collects the
// exit status of every child of this process meanwhile, the processes
// passed to it because their parent ended first among them.
//
// It returns 0 for a stop it began that Node ended as a stop: by exiting
// 143 or 130, or by dying of SIGTERM or SIGINT. Otherwise it returns
// Node's own code, as when the app fails to start, finds its port taken,
// or exits 0 with nothing left to do: Run never starts it again.
// If Node has not ended StopBound after the SIGTERM, Run sends it
// SIGKILL, and returns 137 and an error saying so. A start that fails
// returns 1 and the error.
func Run(ctx context.Context, argv, env []string) (exitCode int, err error) {
	if len(argv) == 0 {
		return 1, errors.New("supervise: no command")
	}
	// Before the start, so no stop that comes after it is missed
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigs)
	becomeSubreaper()

	p, status, err := launch(argv, env)
	if err != nil {
		return 1, err
	}
	defer func() { _ = p.Release() }()

	done := ctx.Done()
	stopping := false
	timer := time.NewTimer(stopBound) // armed at the stop
	timer.Stop()
	defer timer.Stop()
	var bound <-chan time.Time
	for {
		select {
		case <-sigs:
		case <-done:
			done = nil
		case ws := <-status:
			return code(ws, stopping), nil
		case <-bound:
			reap.signal(p.Pid, syscall.SIGKILL)
			<-status
			return killedCode, fmt.Errorf("node did not stop within %s", stopBound)
		}
		if !stopping {
			stopping = true
			reap.signal(p.Pid, syscall.SIGTERM)
			timer.Reset(stopBound)
			bound = timer.C
		}
	}
}

// code is Run's code for a Node that ended with ws, in a stop Run began
// when stopping is true.
func code(ws syscall.WaitStatus, stopping bool) int {
	var c int
	switch {
	case ws.Exited():
		c = ws.ExitStatus()
	case ws.Signaled():
		c = 128 + int(ws.Signal())
	default:
		c = 1
	}
	if stopping && (c == 128+int(syscall.SIGTERM) || c == 128+int(syscall.SIGINT)) {
		return 0
	}
	return c
}

// launch starts argv in a process group of its own, with /dev/null as its
// stdin, and this process's stdout and stderr. The channel it returns
// receives the process's exit status.
func launch(argv, env []string) (*os.Process, <-chan syscall.WaitStatus, error) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = null.Close() }()
	reap.ensure()
	// Held from the start to the claim, so the reaper cannot hand on the
	// process's end before it is claimed
	reap.mu.Lock()
	defer reap.mu.Unlock()
	p, err := os.StartProcess(argv[0], argv, &os.ProcAttr{
		Env:   env,
		Files: []*os.File{null, os.Stdout, os.Stderr},
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	})
	if err != nil {
		return nil, nil, err
	}
	status := make(chan syscall.WaitStatus, 1)
	reap.waiting[p.Pid] = status
	reap.wakeUp()
	return p, status, nil
}

// reap is the process's one reaper. A process can have only one: two
// goroutines calling Wait4(-1) would each collect the other's children.
var reap = &reaper{
	wake:    make(chan struct{}, 1),
	waiting: make(map[int]chan<- syscall.WaitStatus),
}

// reaper collects the exit status of every child of the process, with one
// goroutine calling Wait4(-1), and hands each to the Run that started it.
// The statuses of processes nobody here started, such as those passed to
// PID 1 when their parent ends first, are dropped once collected.
type reaper struct {
	once sync.Once
	wake chan struct{} // a child now exists, for Wait4 to wait for

	mu      sync.Mutex
	waiting map[int]chan<- syscall.WaitStatus // started, and not yet collected
}

// ensure starts r's goroutine, once.
func (r *reaper) ensure() {
	r.once.Do(func() { go r.run() })
}

func (r *reaper) run() {
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, 0, nil)
		switch {
		case err == nil:
			r.reaped(pid, ws)
		case errors.Is(err, syscall.EINTR):
		default:
			// ECHILD: no child exists until the next start
			<-r.wake
		}
	}
}

// reaped hands pid's status to the Run that started it, if one did.
func (r *reaper) reaped(pid int, ws syscall.WaitStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.waiting[pid]; ok {
		delete(r.waiting, pid)
		c <- ws
	}
}

// signal sends sig to pid, a process Run started, unless r has collected
// it already: until then the PID is that process's, a zombie's at worst,
// and cannot name another. Once collected, its status is on its way to
// Run, which needs no signal sent.
func (r *reaper) signal(pid int, sig syscall.Signal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.waiting[pid]; ok {
		_ = syscall.Kill(pid, sig) // ESRCH: a zombie's, which status will say
	}
}

// wakeUp tells r's goroutine that a child exists.
func (r *reaper) wakeUp() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}
