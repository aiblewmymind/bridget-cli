package lock

import (
	"context"
	"testing"
	"time"
)

func TestLockSecondWaitsThenBusy(t *testing.T) {
	t.Setenv("BRIDGET_HOME", t.TempDir())
	rel, err := Acquire(context.Background(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	go func() { time.Sleep(200 * time.Millisecond); rel() }()
	rel2, err := Acquire(context.Background(), time.Second)
	if err != nil {
		t.Fatalf("second should acquire after the holder releases: %v", err)
	}
	defer rel2()
	if _, err := Acquire(context.Background(), 100*time.Millisecond); err != ErrBusy {
		t.Fatalf("want ErrBusy, got %v", err)
	}
}
