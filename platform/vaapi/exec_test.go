package vaapi

import (
	"errors"
	"testing"
	"time"
)

func TestExecutorTimeoutMarksDead(t *testing.T) {
	e := newExecutor()
	defer e.stop()
	if err := e.call(time.Second, func() {}); err != nil {
		t.Fatal(err)
	}
	block := make(chan struct{})
	defer close(block)
	if err := e.call(20*time.Millisecond, func() { <-block }); !errors.Is(err, ErrTimeout) {
		t.Fatalf("got %v, want ErrTimeout", err)
	}
	ran := false
	if err := e.call(time.Second, func() { ran = true }); !errors.Is(err, ErrDeviceLost) || ran {
		t.Fatalf("after timeout: %v ran=%v", err, ran)
	}
}

func TestExecutorPanicIsContained(t *testing.T) {
	e := newExecutor()
	defer e.stop()
	if err := e.call(time.Second, func() { panic("boom") }); !errors.Is(err, ErrDeviceLost) {
		t.Fatalf("got %v", err)
	}
}

func TestExecutorStop(t *testing.T) {
	e := newExecutor()
	e.stop()
	e.stop()
	if err := e.call(time.Second, func() {}); !errors.Is(err, ErrDeviceLost) {
		t.Fatalf("got %v", err)
	}
}
