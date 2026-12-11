package idiomatic

import (
	"context"
	"errors"
)

// AsyncSend sends v to ch on a separate goroutine; removing `go` blocks
// synchronously on an unbuffered channel and deadlocks/fails the caller.
func AsyncSend(ch chan int, v int) {
	go func() {
		ch <- v
	}()
}

// TrackDeferred runs fn and appends "after" via defer; dropping `defer`
// flips the recorded order.
func TrackDeferred(fn func(*[]string)) (events []string) {
	defer func() {
		events = append(events, "after")
	}()
	fn(&events)
	return events
}

// TryRecv performs a non-blocking receive from ch.
func TryRecv(ch <-chan int) (int, bool) {
	select {
	case v := <-ch:
		return v, true
	default:
		return 0, false
	}
}

// PropagateCtx passes ctx to check and surfaces any error.
func PropagateCtx(ctx context.Context, check func(context.Context) error) error {
	if err := check(ctx); err != nil {
		return err
	}
	return nil
}

// CheckErr returns "ok" when err is nil and "fail" otherwise.
func CheckErr(err error) string {
	if err == nil {
		return "ok"
	}
	return "fail"
}

var ErrBoom = errors.New("boom")
