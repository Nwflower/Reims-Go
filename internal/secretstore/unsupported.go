//go:build !windows && !linux && (!darwin || !cgo)

package secretstore

const Provider = "unsupported"

func Native() Store { return provider{} }
