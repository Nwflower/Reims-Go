package vmuse_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"sync/atomic"
	"testing"

	"github.com/Nwflower/reims-go/internal/console"
	"github.com/Nwflower/reims-go/internal/plugin/sidecarproc"
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
	"github.com/Nwflower/reims-go/internal/testutil/socketdir"
	p "github.com/Nwflower/reims-go/pkg/pluginproto"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

// Exercise real framed RPC, Unix QMP, lifecycle file locking and pointer
// probing. Synthetic 32x24 dumps isolate host overhead from GPU costs.
func BenchmarkConsoleRPC(b *testing.B) {
	const n = 8
	for _, label := range []string{"serial8", "guardedSerial8", "batch8"} {
		b.Run(label, func(b *testing.B) {
			dir := socketdir.New(b)
			listener, err := net.Listen("unix", qmp.SocketPath(dir))
			if err != nil {
				b.Fatal(err)
			}
			defer listener.Close()
			var mice, locks atomic.Int64
			go func() {
				for {
					c, err := listener.Accept()
					if err != nil {
						return
					}
					fmt.Fprintln(c, `{"QMP":{}}`)
					scan := bufio.NewScanner(c)
					for scan.Scan() {
						var req struct {
							Execute   string
							Arguments struct{ Filename string }
						}
						if json.Unmarshal(scan.Bytes(), &req) != nil {
							break
						}
						switch req.Execute {
						case "query-mice":
							mice.Add(1)
							fmt.Fprintln(c, `{"return":[{"absolute":true,"current":true}]}`)
							continue
						case "screendump":
							if os.WriteFile(req.Arguments.Filename, append([]byte("P6\n32 24\n255\n"), make([]byte, 32*24*3)...), 0600) != nil {
								c.Close()
								return
							}
						}
						fmt.Fprintln(c, `{"return":{}}`)
					}
					c.Close()
				}
			}()
			m := console.NewManager()
			defer m.Close()
			a, z := net.Pipe()
			defer a.Close()
			defer z.Close()
			host := sidecarproc.NewRPCConn(a, a)
			defer host.Close()
			sdk := pluginsdk.NewWithIO(z, z)
			go sdk.Serve(b.Context())
			host.Handle("host/console.pointer", func(ctx context.Context, raw json.RawMessage) (any, error) {
				var step p.ConsoleStep
				if err := json.Unmarshal(raw, &step); err != nil {
					return nil, err
				}
				locks.Add(1)
				return nil, m.WithSession(ctx, dir, func(s *console.Session) error {
					if err := s.PointerAvailable(); err != nil {
						return err
					}
					return qmp.MouseMove(s, step.X, step.Y, 32, 24)
				})
			})
			host.Handle("host/console.batch", func(ctx context.Context, raw json.RawMessage) (any, error) {
				var req p.ConsoleBatchParams
				if err := json.Unmarshal(raw, &req); err != nil {
					return nil, err
				}
				plan, err := vmuse.Compile(req)
				if err != nil {
					return nil, err
				}
				locks.Add(1)
				var result p.ConsoleBatchResult
				err = m.WithSession(ctx, dir, func(s *console.Session) error {
					var runErr error
					result, runErr = plan.Run(s, dir, vmuse.Guard{Verify: func(c context.Context) error { return c.Err() }, Identity: func() error { return nil }})
					return runErr
				})
				return result, err
			})
			req := p.ConsoleBatchParams{Version: 1, VM: "vm"}
			for i := range n {
				req.Steps = append(req.Steps, p.ConsoleStep{Action: "mouse_move", X: i, Y: i})
			}
			b.ReportAllocs()
			for b.Loop() {
				if label == "batch8" {
					if err := sdk.CallHost(b.Context(), "host/console.batch", req, nil); err != nil {
						b.Fatal(err)
					}
				} else {
					for _, step := range req.Steps {
						method := "host/console.pointer"
						var payload any = step
						if label == "guardedSerial8" {
							method = "host/console.batch"
							payload = p.ConsoleBatchParams{VM: "vm", Version: 1, Steps: []p.ConsoleStep{step}}
						}
						if err := sdk.CallHost(b.Context(), method, payload, nil); err != nil {
							b.Fatal(err)
						}
					}
				}
			}
			b.ReportMetric(float64(mice.Load())/float64(b.N), "query-mice/op")
			b.ReportMetric(float64(locks.Load())/float64(b.N), "lock-pairs/op")
		})
	}
}
