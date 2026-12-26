package runtime

import goruntime "runtime"

func testControlName() string {
	if goruntime.GOOS == "windows" {
		return "reims-ctl.exe"
	}
	return "reims-ctl"
}

func testQemuName() string {
	if goruntime.GOOS == "windows" {
		return "qemu-system-x86_64.exe"
	}
	return "qemu-system-x86_64"
}

func testControlRel() string { return "bin/" + testControlName() }

func testQemuRel() string { return "qemu/bin/" + testQemuName() }
