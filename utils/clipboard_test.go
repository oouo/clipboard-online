package utils

import (
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lxn/win"
)

func TestClipboardKeepsOpeningThread(t *testing.T) {
	previous := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(previous)

	var openedOn, closedOn uint32
	session := clipboardSession{
		open: func(win.HWND) bool {
			openedOn = win.GetCurrentThreadId()
			return true
		},
		close: func() bool {
			closedOn = win.GetCurrentThreadId()
			return closedOn == openedOn
		},
	}
	done := make(chan struct{})
	defer close(done)
	err := session.run(0, func() error {
		// 让另一个协程绑定调度器可用的线程, 迫使未绑定的调用方切换线程.
		ready := make(chan struct{})
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			close(ready)
			<-done
		}()
		<-ready
		return nil
	})
	if openedOn == 0 || openedOn != closedOn {
		t.Errorf("clipboard opened on thread %d and closed on %d", openedOn, closedOn)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestClipboardSessionFailures(t *testing.T) {
	readErr := errors.New("read failed")
	tests := []struct {
		name            string
		openOK, closeOK bool
		operationErr    error
		wantError       string
	}{
		{"open", false, true, nil, "OpenClipboard"},
		{"read", true, true, readErr, "read failed"},
		{"close", true, false, nil, "CloseClipboard"},
		{"read and close", true, false, readErr, "CloseClipboard"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls, closes int
			session := clipboardSession{
				open: func(win.HWND) bool { return tc.openOK },
				close: func() bool {
					closes++
					return tc.closeOK
				},
			}
			err := session.run(0, func() error {
				calls++
				return tc.operationErr
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("got %v, want %q", err, tc.wantError)
			}
			if tc.operationErr != nil && !errors.Is(err, tc.operationErr) {
				t.Errorf("lost operation error: %v", err)
			}
			want := 0
			if tc.openOK {
				want = 1
			}
			if calls != want || closes != want {
				t.Errorf("calls = %d, closes = %d, want %d each", calls, closes, want)
			}
		})
	}
}

func TestClipboardSessionReleasesAfterPanic(t *testing.T) {
	closes := 0
	session := clipboardSession{
		open: func(win.HWND) bool { return true },
		close: func() bool {
			closes++
			return true
		},
	}
	func() {
		defer func() {
			if recover() != "failed" {
				t.Fatal("expected clipboard operation panic")
			}
		}()
		session.run(0, func() error { panic("failed") })
	}()
	if err := session.run(0, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if closes != 2 {
		t.Errorf("closed %d times, want 2", closes)
	}
}

func TestClipboardSessionSerializesRequests(t *testing.T) {
	var busy int32
	session := clipboardSession{
		open:  func(win.HWND) bool { return atomic.CompareAndSwapInt32(&busy, 0, 1) },
		close: func() bool { return atomic.CompareAndSwapInt32(&busy, 1, 0) },
	}
	const requests = 8
	results := make(chan error, requests)
	for i := 0; i < requests; i++ {
		go func() {
			results <- session.run(0, func() error {
				runtime.Gosched()
				return nil
			})
		}()
	}
	for i := 0; i < requests; i++ {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
}
