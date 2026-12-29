// Package vmmadapter bridges the frozen v1.5 native-mode Supervisor to the
// concrete reims-vmm Control Plane v1 client, capability-probing CLI builder,
// and process-isolation/exit verification layers.
package vmmadapter

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/executil"
	"github.com/Nwflower/reims-go/internal/linux/vmmdriver"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
)

var (
	// ErrUnsupportedLoadState indicates the target reims-vmm binary lacks the
	// --load-state flag required to safely resume a suspended instance (v1.5 §8).
	ErrUnsupportedLoadState = errors.New("reims-vmm binary does not support --load-state; refusing cold boot of suspended VM")
	// ErrArtifactFingerprintMismatch indicates the target reims-vmm binary failed
	// SHA-256 verification required before resuming a suspended VM (v1.5 §8).
	ErrArtifactFingerprintMismatch = errors.New("reims-vmm binary SHA-256 fingerprint verification failed")
)

// BinaryCapabilities summarizes optional v1.5 native-mode CLI flags supported
// by a specific reims-vmm executable (D3 capability probe + clean downgrade).
type BinaryCapabilities struct {
	SHA256           string `json:"sha256,omitempty"`
	NativeFullscreen bool   `json:"native_fullscreen"`
	ExitHotkey       bool   `json:"exit_hotkey"`
	LoadState        bool   `json:"load_state"`
	SaveStateOnExit  bool   `json:"save_state_on_exit"`
	PrefaultLimitMiB bool   `json:"prefault_limit_mib"`
}

// NativeLaunchOptions configures optional v1.5 native-mode launch flags for
// one supervised VM session.
type NativeLaunchOptions struct {
	NativeFullscreen    bool
	ExitHotkey          string
	PrefaultLimitMiB    int
	LoadStatePath       string
	SaveStateOnExitPath string
	// ExpectedBinarySHA256, when non-empty (mandatory when LoadStatePath != ""),
	// verifies the exact SHA-256 digest of the reims-vmm binary before launch.
	ExpectedBinarySHA256 string
}

type capCacheKey struct {
	path    string
	size    int64
	modNano int64
	sha256  string
}

var (
	capCacheMu sync.Mutex
	capCache   = make(map[capCacheKey]BinaryCapabilities)
)

// ParseBootHelpCapabilities matches exact whitespace-delimited CLI option
// tokens from `reims-vmm boot --help` output (never arbitrary substrings).
func ParseBootHelpCapabilities(helpText string) BinaryCapabilities {
	var caps BinaryCapabilities
	for _, field := range strings.Fields(helpText) {
		tok := strings.TrimRight(field, ",:;")
		switch tok {
		case "--native-fullscreen":
			caps.NativeFullscreen = true
		case "--exit-hotkey":
			caps.ExitHotkey = true
		case "--load-state":
			caps.LoadState = true
		case "--save-state-on-exit":
			caps.SaveStateOnExit = true
		case "--prefault-limit-mib":
			caps.PrefaultLimitMiB = true
		}
	}
	return caps
}

// ProbeBinaryCapabilities computes the SHA-256 fingerprint of exePath and runs
// `<exePath> boot --help` with a bounded timeout. Non-zero exit codes are NEVER
// trusted or cached (P1-5).
func ProbeBinaryCapabilities(ctx context.Context, exePath string) (BinaryCapabilities, error) {
	return probeBinary(ctx, exePath, "", nil, readBootHelp)
}

type helpProbe func(context.Context, string) ([]byte, error)

func probeBinary(ctx context.Context, exePath, expected string, supplied *BinaryCapabilities, probe helpProbe) (BinaryCapabilities, error) {
	if expected != "" && !reclaim.IsValidSHA256Hex(expected) {
		return BinaryCapabilities{}, ErrArtifactFingerprintMismatch
	}
	exePath = strings.TrimSpace(exePath)
	if exePath == "" {
		return BinaryCapabilities{}, fmt.Errorf("empty reims-vmm executable path")
	}
	absPath, err := filepath.Abs(exePath)
	if err != nil {
		return BinaryCapabilities{}, err
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return BinaryCapabilities{}, fmt.Errorf("stat reims-vmm (%s): %w", absPath, err)
	}
	digest, err := reclaim.HashFileSHA256(absPath)
	if err != nil {
		return BinaryCapabilities{}, fmt.Errorf("hash reims-vmm (%s): %w", absPath, err)
	}
	if expected != "" && !strings.EqualFold(digest, expected) {
		return BinaryCapabilities{}, fmt.Errorf("%w: %s", ErrArtifactFingerprintMismatch, absPath)
	}
	if supplied != nil {
		caps := *supplied
		caps.SHA256 = digest
		return caps, nil
	}
	key := capCacheKey{path: absPath, size: info.Size(), modNano: info.ModTime().UnixNano(), sha256: digest}
	capCacheMu.Lock()
	if cached, ok := capCache[key]; ok {
		capCacheMu.Unlock()
		return cached, nil
	}
	capCacheMu.Unlock()

	out, runErr := probe(ctx, absPath)
	if runErr != nil {
		return BinaryCapabilities{}, fmt.Errorf("probe reims-vmm boot --help (%s): %w", absPath, runErr)
	}
	caps := ParseBootHelpCapabilities(string(out))
	caps.SHA256 = digest
	capCacheMu.Lock()
	capCache[key] = caps
	capCacheMu.Unlock()
	return caps, nil
}

func readBootHelp(ctx context.Context, path string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return executil.CommandHidden(probeCtx, path, "boot", "--help").CombinedOutput()
}

// BuildNativeBootArgs builds the reims-vmm boot argument list while gating new
// v1.5 flags by probed BinaryCapabilities so older binaries downgrade cleanly,
// and suspended instances fail closed when --load-state or binary SHA-256
// verification fails (v1.5 §8).
func BuildNativeBootArgs(cfg vmmdriver.VMConfig, serialLogPath string, opts NativeLaunchOptions, caps BinaryCapabilities) ([]string, error) {
	actualSHA := strings.ToLower(strings.TrimSpace(caps.SHA256))
	if exp := strings.ToLower(strings.TrimSpace(opts.ExpectedBinarySHA256)); exp != "" {
		if !reclaim.IsValidSHA256Hex(exp) || !reclaim.IsValidSHA256Hex(actualSHA) || actualSHA != exp {
			return nil, fmt.Errorf("%w: got %q, want valid 64-hex %q", ErrArtifactFingerprintMismatch, caps.SHA256, exp)
		}
	}
	if strings.TrimSpace(opts.LoadStatePath) != "" {
		if !caps.LoadState {
			return nil, ErrUnsupportedLoadState
		}
		exp := strings.ToLower(strings.TrimSpace(opts.ExpectedBinarySHA256))
		if !reclaim.IsValidSHA256Hex(exp) || !reclaim.IsValidSHA256Hex(actualSHA) || actualSHA != exp {
			return nil, fmt.Errorf("%w: resuming --load-state requires verified 64-hex binary SHA-256", ErrArtifactFingerprintMismatch)
		}
	}
	args := vmmdriver.BuildBootArgs(cfg, serialLogPath)
	if opts.NativeFullscreen && caps.NativeFullscreen {
		args = append(args, "--native-fullscreen")
	}
	if chord := strings.TrimSpace(opts.ExitHotkey); chord != "" && caps.ExitHotkey {
		args = append(args, "--exit-hotkey", chord)
	}
	if opts.PrefaultLimitMiB > 0 && caps.PrefaultLimitMiB {
		args = append(args, "--prefault-limit-mib", strconv.Itoa(opts.PrefaultLimitMiB))
	}
	if loadPath := strings.TrimSpace(opts.LoadStatePath); loadPath != "" {
		args = append(args, "--load-state", loadPath)
	}
	if savePath := strings.TrimSpace(opts.SaveStateOnExitPath); savePath != "" && caps.SaveStateOnExit {
		args = append(args, "--save-state-on-exit", savePath)
	}
	return args, nil
}
