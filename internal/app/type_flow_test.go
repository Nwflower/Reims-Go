package app

import (
	"testing"
	"time"
)

func TestRemoteTextWorkerExitsWithPendingTextOnClosedQueue(t *testing.T) {
	queue := make(chan remoteTextItem, 1)
	queue <- remoteTextItem{text: "pending input"}
	close(queue)
	done := make(chan struct{})
	go func() {
		defer close(done)
		new(App).runRemoteTextQueue(vmKey("removed-test-vm"), "removed-test-vm", queue)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker kept draining the closed queue")
	}
}
