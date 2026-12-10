package idiomatic

import (
	"context"
	"slices"
	"testing"
)

func TestAsyncSend(t *testing.T) {
	ch := make(chan int)
	AsyncSend(ch, 7)
	if got := <-ch; got != 7 {
		t.Fatalf("got %d, want 7", got)
	}
}

func TestTrackDeferred(t *testing.T) {
	var seenInside []string
	got := TrackDeferred(func(events *[]string) {
		*events = append(*events, "during")
		seenInside = slices.Clone(*events)
	})
	if !slices.Equal(seenInside, []string{"during"}) {
		t.Fatalf("seenInside = %v, want [during]", seenInside)
	}
	if !slices.Equal(got, []string{"during", "after"}) {
		t.Fatalf("got = %v, want [during after]", got)
	}
}

func TestTryRecv(t *testing.T) {
	ch := make(chan int, 1)
	if v, ok := TryRecv(ch); ok || v != 0 {
		t.Fatalf("empty TryRecv = (%d, %v), want (0, false)", v, ok)
	}
	ch <- 42
	if v, ok := TryRecv(ch); !ok || v != 42 {
		t.Fatalf("ready TryRecv = (%d, %v), want (42, true)", v, ok)
	}
}

func TestPropagateCtx(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "ok")
	err := PropagateCtx(ctx, func(c context.Context) error {
		if c == nil || c.Value(key{}) != "ok" {
			return ErrBoom
		}
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := PropagateCtx(ctx, func(context.Context) error { return ErrBoom }); err != ErrBoom {
		t.Fatalf("got %v, want %v", err, ErrBoom)
	}
}

func TestCheckErr(t *testing.T) {
	if got := CheckErr(nil); got != "ok" {
		t.Fatalf("CheckErr(nil) = %q, want ok", got)
	}
	if got := CheckErr(ErrBoom); got != "fail" {
		t.Fatalf("CheckErr(ErrBoom) = %q, want fail", got)
	}
}
