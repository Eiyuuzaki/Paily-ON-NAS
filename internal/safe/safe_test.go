package safe

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// A panic in a detached task must be contained. If this guarantee regresses the
// whole test binary dies here, which is exactly the production failure mode.
func TestGoRecoversPanic(t *testing.T) {
	done := make(chan struct{})
	Go("panics", func() {
		defer close(done)
		panic("boom")
	})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("task never finished; a panic probably escaped")
	}

	// The process keeps scheduling work after the panic.
	again := make(chan struct{})
	Go("after-panic", func() { close(again) })
	select {
	case <-again:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler stalled after a recovered panic")
	}
}

func TestGroupWaitDrainsTasks(t *testing.T) {
	var ran atomic.Int32
	g := &Group{}
	for i := 0; i < 3; i++ {
		g.Go("slow", func() {
			time.Sleep(50 * time.Millisecond)
			ran.Add(1)
		})
	}
	if !g.Wait(2 * time.Second) {
		t.Fatal("Wait reported unfinished work while every task fits the budget")
	}
	if got := ran.Load(); got != 3 {
		t.Fatalf("Wait returned before tasks completed: ran=%d, want 3", got)
	}
}

func TestGroupWaitTimesOut(t *testing.T) {
	g := &Group{}
	release := make(chan struct{})
	g.Go("stuck", func() { <-release })
	if g.Wait(50 * time.Millisecond) {
		t.Fatal("Wait reported a drain while a task was still blocked")
	}
	close(release)
	if !g.Wait(2 * time.Second) {
		t.Fatal("Wait did not observe the released task finishing")
	}
}

func TestGroupWaitIncludesTasksAddedWhileWaiting(t *testing.T) {
	g := &Group{}
	firstRelease := make(chan struct{})
	secondRelease := make(chan struct{})
	g.Go("first", func() { <-firstRelease })

	waitStarted := make(chan struct{})
	waitResult := make(chan bool, 1)
	go func() {
		close(waitStarted)
		waitResult <- g.Wait(2 * time.Second)
	}()
	<-waitStarted

	g.Go("second", func() { <-secondRelease })
	close(firstRelease)

	select {
	case drained := <-waitResult:
		if drained {
			t.Fatal("Wait returned true while a task added during the wait was blocked")
		}
	case <-time.After(50 * time.Millisecond):
	}

	close(secondRelease)
	if !g.Wait(2 * time.Second) {
		t.Fatal("Wait did not observe the added task finishing")
	}
}

// A panic must still release the group's accounting, otherwise a shutdown wait
// would hang on work that is already gone.
func TestGroupWaitSurvivesPanickingTask(t *testing.T) {
	g := &Group{}
	g.Go("panics", func() { panic("boom") })
	if !g.Wait(2 * time.Second) {
		t.Fatal("Wait blocked on a task that panicked")
	}
}

// Call reports the panic so state-owning callers can fail closed.
func TestCallReportsPanic(t *testing.T) {
	if !Call("panics", func() { panic("boom") }) {
		t.Fatal("Call did not report the panic")
	}
	if Call("fine", func() {}) {
		t.Fatal("Call reported a panic that did not happen")
	}
}

// A panicking resident loop must restart, not die silently until process
// restart (reaudit5 concurrency M2); cancellation still stops it for good.
func TestGoLoopRestartsAfterPanic(t *testing.T) {
	oldBase, oldMax := loopRestartBase, loopRestartMax
	loopRestartBase, loopRestartMax = time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { loopRestartBase, loopRestartMax = oldBase, oldMax })

	ctx, cancel := context.WithCancel(context.Background())
	var runs atomic.Int32
	restarted := make(chan struct{})
	GoLoop(ctx, "flaky", func() {
		if runs.Add(1) == 1 {
			panic("boom")
		}
		close(restarted)
		<-ctx.Done()
	})
	select {
	case <-restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("loop never restarted after panic")
	}
	cancel()
	// A normal return is final: no restart spin after cancellation.
	time.Sleep(50 * time.Millisecond)
	if got := runs.Load(); got != 2 {
		t.Fatalf("runs = %d, want 2 (panic + restart, then stop)", got)
	}
}
