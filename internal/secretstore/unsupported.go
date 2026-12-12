//go:build !windows && (!darwin || !cgo)

package secretstore

const Provider = "unsupported"

func Native() Store { return provider{} }
