package childproc

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSuspendWhile(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := Start(cmd); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	ended, done := make(chan struct{}), make(chan struct{})
	go func() {
		SuspendWhile(cmd, ended, stop.Load)
		close(done)
	}()
	want := func(state string) {
		t.Helper()
		var is string
		for start := time.Now(); time.Since(start) < 5*time.Second; time.Sleep(10 * time.Millisecond) {
			stat, _ := os.ReadFile("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/stat")
			if is = strings.Fields(string(stat))[2]; is == state {
				return
			}
		}
		t.Fatalf("the program's state is %s, not %s", is, state)
	}
	for range 2 {
		want("S")
		stop.Store(true)
		want("T")
		stop.Store(false)
	}
	want("S")
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	close(ended)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("it doesn't end with the program")
	}
}
