package guestlink

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Nwflower/reims-go/internal/host"
)

func pathContains(parent, child string) bool {
	parent = strings.ToLower(filepath.Clean(parent))
	child = strings.ToLower(filepath.Clean(child))
	return child == parent || strings.HasPrefix(child, strings.TrimRight(parent, string(os.PathSeparator))+string(os.PathSeparator))
}

func FolderPathsOverlap(first, second string) bool {
	return first != "" && second != "" && (pathContains(first, second) || pathContains(second, first))
}

func CanonicalPolicyPath(path string) string {
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	if runtime.GOOS == "windows" {
		if volume, err := host.ResolveDirectoryVolume(abs); err == nil {
			return volume.CanonicalPath
		}
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

type FolderPathPolicy struct {
	dataRoot string
	subtrees []string
	roots    []string
}

func FolderPolicyForRoot(dataRoot string) FolderPathPolicy {
	profile := os.Getenv("USERPROFILE")
	systemDrive := os.Getenv("SystemDrive")
	policy := FolderPathPolicy{
		dataRoot: CanonicalPolicyPath(dataRoot),
		subtrees: []string{os.Getenv("SystemRoot"), os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"),
			os.Getenv("ProgramData"), os.Getenv("APPDATA"), os.Getenv("LOCALAPPDATA")},
		roots: []string{profile},
	}
	if systemDrive != "" {
		root := systemDrive + string(os.PathSeparator)
		policy.subtrees = append(policy.subtrees, filepath.Join(root, "Program Files"),
			filepath.Join(root, "Program Files (x86)"), filepath.Join(root, "ProgramData"))
		policy.roots = append(policy.roots, filepath.Join(root, "Users"))
	}
	if profile != "" {
		policy.subtrees = append(policy.subtrees, filepath.Join(profile, ".ssh"))
	}
	for i, path := range policy.subtrees {
		policy.subtrees[i] = CanonicalPolicyPath(path)
	}
	for i, path := range policy.roots {
		policy.roots[i] = CanonicalPolicyPath(path)
	}
	return policy
}

func (p FolderPathPolicy) Blocked(path string) bool {
	if filepath.Dir(path) == path || FolderPathsOverlap(p.dataRoot, path) {
		return true
	}
	for _, tree := range p.subtrees {
		if FolderPathsOverlap(tree, path) {
			return true
		}
	}
	for _, root := range p.roots {
		if root != "" && pathContains(path, root) {
			return true
		}
	}
	return false
}

func FolderVolumeIssue(policy FolderPathPolicy, vol host.DirectoryVolume, err error) string {
	if errors.Is(err, os.ErrNotExist) {
		return "missing"
	}
	if err != nil || !vol.FixedInternal || vol.IsVolumeRoot || (runtime.GOOS == "windows" && vol.VolumeGUID == "") ||
		policy.Blocked(vol.CanonicalPath) {
		return "blocked"
	}
	return ""
}
