package app

import (
	"strings"
	"testing"
)

func TestAnnotateLinuxDoctorReport(t *testing.T) {
	report := "ok   /dev/kvm: usable\nFAIL arm64 bundle: missing kexts\nok   vulkan: ok"
	got := annotateLinuxDoctorReport(report)
	if !strings.Contains(got, "Linux 移植版自检解读") {
		t.Fatalf("expected platform note for arm64 bundle failure, got: %s", got)
	}
	if !strings.Contains(got, "FAIL arm64 bundle") {
		t.Fatalf("original report line was lost: %s", got)
	}
	if twice := annotateLinuxDoctorReport(got); twice != got {
		t.Fatalf("annotation is not idempotent")
	}
}

func TestAnnotateLinuxDoctorReportNoArm64Failure(t *testing.T) {
	report := "ok   /dev/kvm: usable\nok   vulkan: ok"
	if got := annotateLinuxDoctorReport(report); got != report {
		t.Fatalf("unexpected annotation on a clean report: %s", got)
	}
}
