package childproc

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestChildprocHelperProcess is the "anicli" of these tests: it starts a
// long sleep through Start, prints its pid and waits to be killed.
func TestChildprocHelperProcess(t *testing.T) {
	if os.Getenv("CHILDPROC_HELPER") != "1" {
		t.Skip("helper process")
	}
	cmd := exec.Command("sleep", "60")
	if err := Start(cmd); err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
	fmt.Println(cmd.Process.Pid)
	time.Sleep(time.Minute)
}

func alive(pid int) bool {
	// A child reparented to init is reaped by it; until then signal 0 succeeds.
	if err := syscall.Kill(pid, 0); err != nil {
		return false
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	// A zombie ("Z") is dead already.
	fields := strings.Fields(string(stat))
	return len(fields) > 2 && fields[2] != "Z"
}

func waitGone(pid int, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if !alive(pid) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// A helper dies with anicli even when anicli is killed with SIGKILL, which
// gives it no chance to stop its helpers itself.
func TestStartedProcessDiesWithItsParent(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep not installed")
	}
	parent := exec.Command(os.Args[0], "-test.run=^TestChildprocHelperProcess$")
	parent.Env = append(os.Environ(), "CHILDPROC_HELPER=1")
	out, err := parent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		_ = parent.Process.Kill()
		t.Fatalf("helper: %v %q", err, line)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		_ = parent.Process.Kill()
		t.Fatalf("helper said %q", line)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if !alive(pid) {
		t.Fatal("child not running")
	}
	_ = parent.Process.Kill()
	_ = parent.Wait()
	if !waitGone(pid, 3*time.Second) {
		t.Fatalf("child %d outlived its killed parent", pid)
	}
}

// A goroutine that locks its thread and returns ends that thread; a child
// it started must not die with the thread, only with the process.
func TestStartedProcessOutlivesTheThreadThatAskedForIt(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep not installed")
	}
	cmd := exec.Command("sleep", "60")
	errc := make(chan error, 1)
	go func() {
		runtime.LockOSThread() // returning while locked ends this thread
		errc <- Start(cmd)
	}()
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	// Give the runtime time to end the thread; the child must still run.
	time.Sleep(300 * time.Millisecond)
	runtime.GC()
	time.Sleep(200 * time.Millisecond)
	if !alive(cmd.Process.Pid) {
		t.Fatal("child died with the thread that asked for it")
	}
}

func TestOutputCarriesStderrInExitError(t *testing.T) {
	out, err := Output(exec.Command("sh", "-c", "echo out; echo oops >&2; exit 3"))
	if string(out) != "out\n" {
		t.Fatalf("stdout %q", out)
	}
	ee, ok := err.(*exec.ExitError)
	if !ok || ee.ExitCode() != 3 || string(ee.Stderr) != "oops\n" {
		t.Fatalf("err = %#v", err)
	}
	if err := Run(exec.Command("true")); err != nil {
		t.Fatal(err)
	}
}
