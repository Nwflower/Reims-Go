package uihost

import (
	"io"
	"net/http"
	"reflect"
	"testing"
)

type badBindings struct{}

func (badBindings) Stream() io.Reader                           { return nil }
func (badBindings) Handler() http.Handler                       { return nil }
func (badBindings) Callback(func())                             {}
func (badBindings) Channel() []map[string]*struct{ C chan int } { return nil }
func (badBindings) Key() map[float32]string                     { return nil }
func (badBindings) Dynamic() any                                { return nil }
func (badBindings) Status(error)                                {}
func (badBindings) Result() (error, string)                     { return nil, "" }

func TestRejectNonJSONBindings(t *testing.T) {
	for m := range reflect.TypeFor[badBindings]().Methods() {
		if err := validateMethod(m, map[string]bool{}); err == nil {
			t.Errorf("accepted %s %s", m.Name, m.Type)
		}
	}
}
