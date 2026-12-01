//go:build !windows

package host

type keymapHook struct{}

func startKeymapHook(*InputService) *keymapHook { return nil }
func (*keymapHook) refresh()                    {}
func (*keymapHook) Close()                      {}
