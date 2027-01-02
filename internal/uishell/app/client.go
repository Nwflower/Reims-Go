// Package app is the UI process's Wails binding surface. Its package and type
// names deliberately match the single-process app.
package app

import (
	"context"
	"errors"
	"net/http"

	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/uihost"
)

type client struct {
	ctx    context.Context
	conn   *coreipc.Conn
	assets *coreipc.AssetProxyHandler
}

func New(conn *coreipc.Conn, assets *coreipc.AssetProxyHandler) *App {
	return WithContext(context.Background(), conn, assets)
}

func WithContext(ctx context.Context, conn *coreipc.Conn, assets *coreipc.AssetProxyHandler) *App {
	return &App{client: client{ctx, conn, assets}}
}

func (a *App) call(name string, args []any, result any) error {
	err := a.client.conn.Call(a.client.ctx, name, args, result)
	if errors.Is(err, coreipc.ErrClosed) {
		return uihost.ErrDetached
	}
	return err
}

// A binding with no error result cannot reject a Wails promise. Stop this
// session on transport failure instead of leaving a stale window interactive.
func (a *App) failed(error) { _ = a.client.conn.Close() }

func (a *App) PluginAssetHandler() http.Handler {
	return a.client.assets
}
