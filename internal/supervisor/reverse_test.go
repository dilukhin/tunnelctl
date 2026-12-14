package supervisor

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestReverseControlIndependent(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	normal, err := listenControl()
	if err != nil {
		t.Fatal(err)
	}
	defer normal.Close()
	done := make(chan error, 1)
	var starts atomic.Int32
	run := func(ctx context.Context, report func(string)) error {
		starts.Add(1)
		report("готово")
		<-ctx.Done()
		return nil
	}
	go func() { done <- ServeReverse(ctx, "alpha", run) }()
	for {
		select {
		case err := <-done:
			t.Fatal(err)
		case <-ctx.Done():
			t.Fatal("нет владельца")
		case <-time.After(30 * time.Millisecond):
		}
		if starts.Load() == 1 {
			break
		}
	}
	if _, err := listenAt(reverseControl("alpha")); err == nil {
		t.Fatal("дубликат задачи")
	}
	msg, err := ReverseRequest(ctx, "alpha", "status")
	if err != nil || !strings.Contains(msg, "alpha") {
		t.Fatal(msg, err)
	}
	if _, err = ReverseRequest(ctx, "alpha", "restart"); err != nil {
		t.Fatal(err)
	}
	if _, err = ReverseRequest(ctx, "alpha", "stop"); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil || starts.Load() != 2 {
		t.Fatal(starts.Load(), err)
	}
	if _, err := listenControl(); err == nil {
		t.Fatal("канал SOCKS потерял владельца")
	}
}
