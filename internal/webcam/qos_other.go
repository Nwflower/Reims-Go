//go:build !windows

package webcam

func disableProcessPowerThrottling() {}
func promoteCameraThread() func()    { return func() {} }
func beginHighResTimer()             {}
func endHighResTimer()               {}
