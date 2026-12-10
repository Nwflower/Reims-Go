package sidecarproc

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"
)

func TestFinishWritesDeadline(t *testing.T) {
	for _, stage := range []string{"enqueue", "drain"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				stdout, childOut := io.Pipe()
				defer childOut.Close()
				childIn, stdin := io.Pipe()
				defer childIn.Close()
				conn := NewRPCConn(stdout, stdin)
				defer conn.Close()

				if err := conn.Notify(t.Context(), "test/block", nil); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if stage == "enqueue" {
					for range cap(conn.writeCh) {
						if err := conn.Notify(t.Context(), "test/queued", nil); err != nil {
							t.Fatal(err)
						}
					}
				}
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
				defer cancel()
				if err := conn.FinishWrites(ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("FinishWrites returned %v, want deadline exceeded", err)
				}
			})
		})
	}
}
