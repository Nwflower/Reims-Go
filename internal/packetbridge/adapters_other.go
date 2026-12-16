//go:build !windows && !linux

package packetbridge

import "context"

func ListAdapters(context.Context) ([]Adapter, error) { return nil, Available() }

func adapterIsWireless(int) (bool, error) { return false, Available() }

func resolveInterface(string, int) (*adapterInterface, error) { return nil, Available() }
