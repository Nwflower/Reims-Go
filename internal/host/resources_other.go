//go:build !windows && !darwin && !linux

package host

func inspectPlatformResources(_ *Report) {}
