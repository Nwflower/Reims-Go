//go:build darwin

package applevz

import (
	"io"
	"strings"
	"testing"
)

func TestProtocolOne(t *testing.T) {
	const prefix = `{"runtime":"nivfold","protocol_version":1,"supported":true,"resources":{"minimum_cpu_count":2,"maximum_cpu_count":10,"minimum_memory_mib":4096,"maximum_memory_mib":24576}`
	for _, extra := range []string{"", `,"entitled":true`} {
		if _, err := decodeProbe([]byte(prefix + extra + "}")); err != nil {
			t.Fatal(err)
		}
	}
	for _, extra := range []string{`,"entitled":false`, `,"virtualization_supported":false`, `,"protocol_version":2`, `,"resources":{"minimum_cpu_count":20}`} {
		if _, err := decodeProbe([]byte(prefix + extra + "}")); err == nil {
			t.Fatal(extra)
		}
	}
}

func TestBoundedOutputPipe(t *testing.T) {
	var out outputTail
	data := strings.Repeat("x", 100000) + "last"
	if _, err := io.Copy(&out, io.LimitReader(strings.NewReader(data), int64(len(data)))); err != nil {
		t.Fatal(err)
	}
	if out.String() != data[len(data)-8192:] {
		t.Fatal("lost output tail or exceeded limit")
	}
}

func TestRunnerDefaultsRespectLimitsAndExplicitOptions(t *testing.T) {
	b := resourceBounds{MinCPU: 2, MaxCPU: 3, MinRAM: 4096, MaxRAM: 6144, PreferredCPUs: 6}
	cfg := defaultConfig("")
	b.recommend(&cfg, nil)
	if cfg.CPUs != 3 || cfg.MemoryMiB != 6144 {
		t.Fatal(cfg)
	}
	cfg = defaultConfig("")
	b.recommend(&cfg, map[string]any{"cpus": 4, "memory": "8G"})
	if cfg.CPUs != 4 || cfg.MemoryMiB != 8192 || b.validate(cfg) == nil {
		t.Fatal("explicit configuration silently changed")
	}
}
