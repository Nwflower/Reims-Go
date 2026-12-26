package qmp

import (
	"context"
	"errors"
	"time"
)

// CycleLink 通知客体链路断开再接通；即使取消或断开命令结果不明，也尝试恢复接通。
func CycleLink(ctx context.Context, q Executor, name string, hold time.Duration) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, q.Execute("set_link", map[string]any{"name": name, "up": true}))
	}()
	if err := q.Execute("set_link", map[string]any{"name": name, "up": false}); err != nil {
		return err
	}
	timer := time.NewTimer(hold)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// RestoreLink 以新连接恢复链路，避免超时后的旧 QMP 会话回复错位。
func RestoreLink(ctx context.Context, location SocketLocation, name string) error {
	q, err := Dial(ctx, "unix", location.Resolve())
	if err != nil {
		return err
	}
	defer q.Close()
	return q.Execute("set_link", map[string]any{"name": name, "up": true})
}
