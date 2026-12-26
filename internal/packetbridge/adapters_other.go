//go:build !windows && !linux

package packetbridge

import "context"

// ListAdapters reports no packet uplinks on hosts without the Windows capture path.
// NAT and disabled networking do not need an adapter list.
func ListAdapters(context.Context) ([]Adapter, error) { return []Adapter{}, nil }

func adapterIsWireless(int) (bool, error) { return false, Available() }

func resolveInterface(string, int) (*adapterInterface, error) { return nil, Available() }
