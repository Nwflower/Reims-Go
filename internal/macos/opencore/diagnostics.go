package opencore

import (
	"fmt"
	"strings"
)

// EnableBootDiagnostics only operates on a caller-owned disposable OpenCore
// copy. Keep the existing kext arguments and never fall back to qemu-img.
func EnableBootDiagnostics(copyPath string) error {
	_, err := patchImageDirectWith(copyPath, diagnosticArgs)
	return err
}

func diagnosticArgs(src []byte) ([]byte, bool, error) {
	root, err := parsePlistTree(src)
	if err != nil {
		return nil, false, err
	}
	_, args := dictLookup(findAppleNVRAMAddDict(root), "boot-args")
	if args == nil || args.name != "string" || args.selfClosing {
		return nil, false, fmt.Errorf("OpenCore requires an existing boot-args string")
	}
	var flags []string
	for _, flag := range strings.Fields(args.text) {
		if flag != "-v" && !strings.HasPrefix(flag, "serial=") && !strings.HasPrefix(flag, "debug=") {
			flags = append(flags, flag)
		}
	}
	flags = append(flags, "-v", "serial=3", "debug=0x100")
	updated := strings.Join(flags, " ")
	if updated == args.text {
		return nil, false, nil
	}
	out := append([]byte(nil), src[:args.contentStart]...)
	out = append(out, updated...)
	return append(out, src[args.contentEnd:]...), true, nil
}
