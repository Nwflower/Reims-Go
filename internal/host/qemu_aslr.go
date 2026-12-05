package host

import "errors"

const QEMUASLRHelperArg = "--apply-qemu-aslr"

// The elevated helper has no output channel back to the GUI.
const QEMUASLRImagePolicyExitCode = 78

var ErrQEMUASLRImagePolicy = errors.New("a QEMU path filter would shadow an image-wide Windows setting")
