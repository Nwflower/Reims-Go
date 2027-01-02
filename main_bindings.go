//go:build bindings

package main

import (
	"reflect"

	"github.com/Nwflower/reims-go/internal/app"
	"github.com/Nwflower/reims-go/internal/uihost"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
)

// Binding generation only needs the method set. Never enter desktop startup.
func main() {
	if err := uihost.ValidateRemoteBindingSignatures(reflect.TypeFor[*app.App]()); err != nil {
		panic(err)
	}
	if err := wails.Run(&options.App{Bind: []any{&app.App{}}}); err != nil {
		panic(err)
	}
}
