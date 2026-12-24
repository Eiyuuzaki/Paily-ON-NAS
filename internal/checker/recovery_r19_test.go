package checker

import (
	"context"
	"testing"
	"time"
)

func TestWaitRecoveryFailedIgnoresWakeUntilTick(t *testing.T) {
	wake := make(chan struct{}, 1)
	wake <- struct{}{}
	tick := make(chan time.Time, 1)
	result := make(chan bool, 1)

	go func() {
		result <- waitRecovery(context.Background(), wake, tick, true)
	}()

	select {
	case got := <-result:
		t.Fatalf("waitRecovery returned before tick: %v", got)
	case <-time.After(50 * time.Millisecond):
	}

	tick <- time.Now()
	select {
	case got := <-result:
		if !got {
			t.Fatal("waitRecovery returned false after tick")
		}
	case <-time.After(time.Second):
		t.Fatal("waitRecovery did not return after tick")
	}
}

func TestWaitRecoveryWakeReturnsTrue(t *testing.T) {
	wake := make(chan struct{}, 1)
	wake <- struct{}{}
	result := make(chan bool, 1)

	go func() {
		result <- waitRecovery(context.Background(), wake, make(chan time.Time), false)
	}()

	select {
	case got := <-result:
		if !got {
			t.Fatal("waitRecovery returned false after wake")
		}
	case <-time.After(time.Second):
		t.Fatal("waitRecovery did not return after wake")
	}
}

func TestWaitRecoveryCanceledReturnsFalse(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(map[bool]string{false: "not-failed", true: "failed"}[failed], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			result := make(chan bool, 1)

			go func() {
				result <- waitRecovery(ctx, make(chan struct{}), make(chan time.Time), failed)
			}()

			select {
			case got := <-result:
				if got {
					t.Fatal("waitRecovery returned true for canceled context")
				}
			case <-time.After(time.Second):
				t.Fatal("waitRecovery did not return for canceled context")
			}
		})
	}
}
