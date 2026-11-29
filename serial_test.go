package main

import "testing"

func TestCancelled(t *testing.T) {
	if cancelled(nil) {
		t.Fatal("nil cancel channel reported cancelled")
	}
	ch := make(chan struct{})
	if cancelled(ch) {
		t.Fatal("open channel reported cancelled")
	}
	close(ch)
	if !cancelled(ch) {
		t.Fatal("closed channel not reported cancelled")
	}
}
