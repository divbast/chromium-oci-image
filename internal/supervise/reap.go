// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// Package supervise starts the processes PID 1 runs, each in a process
// group of its own, and collects the exit status of every process that
// ends in the container: those it started, and the orphans passed to it
// because their own parent ended first.
//
// A process can have only one reaper: two goroutines calling Wait4(-1)
// would each collect the other's children. So every process the launcher
// starts goes through Start, never through os/exec, whose Wait would race
// the reaper for the status.
package supervise

import (
	"errors"
	"os"
	"sync"
	"syscall"
)

// Process is a process Start started, and the process group it leads.
type Process struct {
	pid  int
	done chan struct{}
	ws   syscall.WaitStatus // set before done is closed
}

// Pid is the process's PID, which is also its process group's ID.
func (p *Process) Pid() int { return p.pid }

// Done is closed once the process has ended and been collected, and what
// is left of its process group has been sent SIGKILL.
func (p *Process) Done() <-chan struct{} { return p.done }

// Status is how the process ended. It is valid once Done is closed.
func (p *Process) Status() syscall.WaitStatus {
	<-p.done
	return p.ws
}

// Signal sends sig to the process's whole group, unless the process has
// been collected already: until then its PID, and so the group's ID, is
// the process's, a zombie's at worst, and cannot name another group. Once
// collected, the group has been sent SIGKILL, and needs nothing more.
func (p *Process) Signal(sig syscall.Signal) {
	reap.mu.Lock()
	defer reap.mu.Unlock()
	if _, ok := reap.waiting[p.pid]; ok {
		_ = syscall.Kill(-p.pid, sig) // ESRCH: a zombie's group, which Done will say
	}
}

// Start starts argv with env, and nothing else, in a process group of its
// own, so that a signal from a terminal reaches PID 1 alone and Signal
// reaches everything the process starts. Its stdin is /dev/null, and its
// stdout and stderr are the files given, or /dev/null for nil.
//
// When the process ends, whether by itself, by a crash or by a signal, the
// reaper sends SIGKILL to what is left of its group, so nothing it started
// runs on without it.
func Start(argv, env []string, stdout, stderr *os.File) (*Process, error) {
	if len(argv) == 0 {
		return nil, errors.New("supervise: no command")
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		return nil, err
	}
	defer func() { _ = null.Close() }()
	if stdout == nil {
		stdout = null
	}
	if stderr == nil {
		stderr = null
	}
	reap.ensure()
	// Held from the start to the claim, so the reaper cannot collect the
	// process before it is claimed
	reap.mu.Lock()
	defer reap.mu.Unlock()
	op, err := os.StartProcess(argv[0], argv, &os.ProcAttr{
		Env:   env,
		Files: []*os.File{null, stdout, stderr},
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	})
	if err != nil {
		return nil, err
	}
	p := &Process{pid: op.Pid, done: make(chan struct{})}
	// The reaper, not os.Process, collects it
	_ = op.Release()
	reap.waiting[p.pid] = p
	reap.wakeUp()
	return p, nil
}

// reap is the process's one reaper.
var reap = &reaper{
	wake:    make(chan struct{}, 1),
	waiting: make(map[int]*Process),
}

// reaper collects the exit status of every child of the process, with one
// goroutine calling Wait4(-1), and hands each to the Process Start made
// for it. The statuses of processes nobody here started, such as those
// passed to PID 1 when their parent ends first, are dropped once
// collected.
type reaper struct {
	once sync.Once
	wake chan struct{} // a child now exists, for Wait4 to wait for

	mu      sync.Mutex
	waiting map[int]*Process // started, and not yet collected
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

// reaped hands pid's status to the Process Start made for it, if it made
// one, once what is left of its group has been sent SIGKILL.
func (r *reaper) reaped(pid int, ws syscall.WaitStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.waiting[pid]
	if !ok {
		return
	}
	delete(r.waiting, pid)
	// The group's ID cannot name another group yet: while a member is
	// left, the kernel gives no process that number, and with none left
	// it would have to hand out every other PID up to pid_max first, in
	// the moment between the collection above and this call
	_ = syscall.Kill(-pid, syscall.SIGKILL) // ESRCH: nothing was left
	p.ws = ws
	close(p.done)
}

// wakeUp tells r's goroutine that a child exists.
func (r *reaper) wakeUp() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}
