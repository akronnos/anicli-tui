package childproc

import (
	"os/exec"
	"runtime"
	"sync"
	"syscall"
)

// The kernel sends a child its parent-death signal when the thread that
// forked it exits, not the process, and Go ends a thread when a goroutine
// locked to it returns (cgo and some libraries lock threads). Children are
// therefore forked by one goroutine that stays locked to its thread for as
// long as anicli runs, so the signal comes only when anicli itself dies.
var (
	spawnerOnce sync.Once
	spawnReqs   chan spawnReq
)

type spawnReq struct {
	cmd  *exec.Cmd
	done chan error
}

func start(cmd *exec.Cmd) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
	spawnerOnce.Do(func() {
		spawnReqs = make(chan spawnReq)
		go spawner()
	})
	done := make(chan error, 1)
	spawnReqs <- spawnReq{cmd: cmd, done: done}
	return <-done
}

func spawner() {
	runtime.LockOSThread() // never unlocked: the thread lives as long as anicli
	for req := range spawnReqs {
		req.done <- req.cmd.Start()
	}
}
