//go:build !windows

package installguide

import (
	"context"
	"testing"
	"time"
)

func TestDefaultRunnerKeepsGuideActiveUntilCancel(t *testing.T) {
	m := NewManager(nil)
	t.Cleanup(m.Close)
	if !m.Start(context.Background(), Guide{Name: "mac", PID: 101}) {
		t.Fatal("Start returned false")
	}
	deadline := time.Now().Add(50 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !m.HasActive("mac", 101) {
			t.Fatal("default runner dropped the guide before Cancel")
		}
		time.Sleep(time.Millisecond)
	}
	if !m.Cancel("mac") {
		t.Fatal("Cancel returned false")
	}
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if !m.HasActive("mac", 101) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("guide stayed active after Cancel")
}
