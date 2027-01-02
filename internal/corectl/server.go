package corectl

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/corectl/processid"
	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

const (
	ping           = "core/ping"
	secondInstance = "core/second_instance"
	closeVM        = "core/close_vm"
	prepareUpdate  = "core/prepare_update"
	confirmUpdate  = "core/confirm_update"
)

type SecondInstance struct {
	Args             []string `json:"args"`
	WorkingDirectory string   `json:"working_directory"`
}

type Info struct {
	processid.Identity
	AppVersion   string `json:"app_version"`
	DataRoot     string `json:"data_root"`
	UIAttached   bool   `json:"ui_attached"`
	NativeActive bool   `json:"native_active"`
}

// Options hooks are invoked concurrently. Drain must stop accepting work and
// drain Core operations without tearing down IPC. Resume undoes a successful
// drain if confirmation fails. Quit signals shutdown after acknowledgement.
// It must return without waiting for InstanceLock.Close, which joins it.
type Options struct {
	AppVersion     string
	DataRoot       func() string
	UIAttached     func() bool
	NativeActive   func() bool
	SecondInstance func(context.Context, SecondInstance) error
	CloseVM        func(context.Context, string, string) error
	Drain          func(context.Context) error
	Resume         func()
	Quit           func()
}

type server struct {
	opts             Options
	id               processid.Identity
	listener         *coreipc.Listener
	stop             chan struct{}
	wg               sync.WaitGroup
	updating         atomic.Bool
	pending          atomic.Pointer[pendingUpdate]
	committedRelease func() // written once on confirmation, read after wg.Wait
}

type pendingUpdate struct {
	root    string
	conn    *coreipc.Conn
	nonce   string
	release func()
}

func (s *server) serve() {
	// Bound concurrent handshakes; a stalled handshake must not block discovery.
	for range 4 {
		s.wg.Go(func() {
			for {
				conn, err := s.listener.Accept()
				if err != nil {
					select {
					case <-s.stop:
						return
					case <-time.After(10 * time.Millisecond):
						continue
					}
				}
				s.wg.Go(func() {
					select {
					case <-s.stop:
						conn.Close()
					case <-conn.Closed():
					}
					conn.Wait()
				})
			}
		})
	}
}

type closeRequest struct {
	Name     string `json:"vm_name"`
	DataRoot string `json:"data_root"`
}
type updateRequest struct {
	AppVersion string `json:"app_version"`
	DataRoot   string `json:"data_root"`
}

type UpdateTarget struct {
	CorePID        uint32 `json:"core_pid"`
	CoreCreateTime int64  `json:"core_create_time"`
	Blocked        bool   `json:"blocked_by_native_session,omitempty"`
	Confirmation   string `json:"confirmation,omitempty"`
}

func (s *server) info() Info {
	o := s.opts
	return Info{Identity: s.id, AppVersion: o.AppVersion, DataRoot: o.DataRoot(),
		UIAttached:   o.UIAttached != nil && o.UIAttached(),
		NativeActive: o.NativeActive != nil && o.NativeActive()}
}

func (s *server) handle(ctx context.Context, c *coreipc.Conn, method string, params json.RawMessage) (any, error) {
	if method == ping {
		return s.info(), nil
	}
	if method == confirmUpdate {
		var nonce string
		p := s.pending.Load()
		if p == nil || p.conn != c || json.Unmarshal(params, &nonce) != nil || nonce != p.nonce || ctx.Err() != nil || !s.pending.CompareAndSwap(p, nil) {
			return nil, coreipc.ErrProtocol
		}
		if s.opts.DataRoot() != p.root || s.opts.NativeActive() {
			p.release()
			s.abortUpdate(true)
			return nil, errors.New("Core changed before update confirmation")
		}
		// Receipt of this nonce proves delivery of the prepare response.
		// Let the client read this last reply before tearing down IPC.
		s.committedRelease = p.release
		s.wg.Go(func() {
			select {
			case <-c.Closed():
			case <-time.After(5 * time.Second):
			}
			s.opts.Quit()
		})
		return nil, nil
	}
	if s.updating.Load() {
		return nil, coreipc.ErrBusy
	}
	switch method {
	case secondInstance:
		var req SecondInstance
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		if s.opts.SecondInstance != nil {
			return nil, s.opts.SecondInstance(ctx, req)
		}
	case closeVM:
		var req closeRequest
		if json.Unmarshal(params, &req) != nil || req.Name == "" || req.DataRoot == "" {
			return nil, coreipc.ErrProtocol
		}
		if s.opts.CloseVM != nil {
			return nil, s.opts.CloseVM(ctx, req.Name, req.DataRoot)
		}
	case prepareUpdate:
		var req updateRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		return s.prepare(ctx, c, req)
	}
	return nil, coreipc.ErrMethodNotFound
}

func (s *server) prepare(ctx context.Context, c *coreipc.Conn, req updateRequest) (UpdateTarget, error) {
	if !s.updating.CompareAndSwap(false, true) {
		return UpdateTarget{}, coreipc.ErrBusy
	}
	committed, drained := false, false
	defer func() {
		if !committed {
			s.abortUpdate(drained)
		}
	}()
	info := s.info()
	if req.AppVersion != info.AppVersion || req.DataRoot != info.DataRoot {
		return UpdateTarget{}, errors.New("Core changed during update")
	}
	if info.NativeActive || info.DataRoot == "" || s.opts.NativeActive == nil {
		return UpdateTarget{Blocked: true}, nil
	}
	if s.opts.Drain == nil || s.opts.Quit == nil {
		return UpdateTarget{}, coreipc.ErrMethodNotFound
	}
	if err := s.opts.Drain(ctx); err != nil {
		if errors.Is(err, ErrUpdateBlockedByNativeSession) {
			return UpdateTarget{Blocked: true}, nil
		}
		return UpdateTarget{}, err
	}
	drained = true
	if err := ctx.Err(); err != nil {
		return UpdateTarget{}, err
	}
	// Ordinary VM writes hold shared journal locks too. Drain them before
	// checking both exclusive locks and the WAL in one critical section.
	release, err := HoldNativeUpdate(info.DataRoot)
	if err != nil {
		return UpdateTarget{Blocked: true}, nil
	}
	if s.opts.NativeActive() || s.opts.DataRoot() != info.DataRoot {
		release()
		return UpdateTarget{Blocked: true}, nil
	}
	p := &pendingUpdate{root: info.DataRoot, conn: c, nonce: rand.Text(), release: release}
	s.pending.Store(p)
	committed = true
	s.wg.Go(func() {
		select {
		case <-c.Closed():
		case <-time.After(5 * time.Second):
		}
		if s.pending.CompareAndSwap(p, nil) {
			p.release()
			s.abortUpdate(true)
		}
	})
	return UpdateTarget{CorePID: s.id.PID, CoreCreateTime: s.id.CreateTime100ns, Confirmation: p.nonce}, nil
}

func (s *server) abortUpdate(drained bool) {
	if drained && s.opts.Resume != nil {
		s.opts.Resume()
	}
	s.updating.Store(false)
}

// WaitAndHoldUpdate waits without any application locks held. The caller owns
// the admission reservation and retains the returned locks through shutdown.
func WaitAndHoldUpdate(ctx context.Context, root string, drained <-chan struct{}) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if drained != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-drained:
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return HoldNativeUpdate(root)
}

// HoldNativeUpdate keeps the final WAL read and the protected action in
// one critical section, taking the same lock order as CheckPreflightClean.
func HoldNativeUpdate(root string) (func(), error) {
	store := journal.NewStore(root)
	recovery, err := store.TryAcquireRecoveryLock()
	if err != nil {
		return nil, errors.Join(ErrUpdateBlockedByNativeSession, err)
	}
	session, err := store.TryAcquireSessionLock()
	if err != nil {
		recovery.Release()
		return nil, errors.Join(ErrUpdateBlockedByNativeSession, err)
	}
	release := func() { session.Release(); recovery.Release() }
	j, _, err := store.Load()
	if err != nil || j.NeedsRecovery() {
		release()
		return nil, errors.Join(ErrUpdateBlockedByNativeSession, err)
	}
	return release, nil
}
