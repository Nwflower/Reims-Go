package wsldriver

import (
	"context"
	"fmt"
	"io"
)

// bootstrapDefaultUser creates the validated Linux user (if absent) and
// configures /etc/wsl.conf so subsequent sessions log in as that user.
func (d *Driver) bootstrapDefaultUser(ctx context.Context, distroName, username string, stdout, stderr io.Writer) error {
	if username == "" {
		return nil
	}
	if !reUnixUser.MatchString(username) {
		return fmt.Errorf("invalid Linux username %q", username)
	}
	// Minimal POSIX script compatible with Ubuntu/Debian/Fedora (useradd) and Alpine (adduser).
	// Passed via --exec /bin/sh -c <script> -- <username> so wsl.exe invokes sh directly
	// without an extra outer shell expansion.
	const script = `set -e
u="$1"
if ! id -u "$u" >/dev/null 2>&1; then
  if command -v useradd >/dev/null 2>&1; then
    useradd -m -s /bin/sh "$u"
  elif command -v adduser >/dev/null 2>&1; then
    adduser -D -s /bin/sh "$u"
  else
    exit 1
  fi
fi
if [ -f /etc/wsl.conf ]; then
  awk -v u="$u" 'BEGIN{in_u=0;done_u=0} /^\[user\]/{in_u=1;print;next} /^\[/{if(in_u&&!done_u){print "default=" u;done_u=1} in_u=0;print;next} {if(in_u&&$0~/^[[:space:]]*default[[:space:]]*=/){print "default=" u;done_u=1;next} print} END{if(!done_u){if(!in_u)print "[user]"; print "default=" u}}' /etc/wsl.conf > /etc/wsl.conf.reims.tmp && mv /etc/wsl.conf.reims.tmp /etc/wsl.conf
else
  printf '[user]\ndefault=%s\n' "$u" > /etc/wsl.conf
fi`
	outBytes, errBytes, err := d.commander().Run(ctx, "-d", distroName, "-u", "root", "--exec", "/bin/sh", "-c", script, "--", username)
	writeDecoded(stdout, outBytes)
	writeDecoded(stderr, errBytes)
	if err != nil {
		return formatWSLError("wsl configure default user", outBytes, errBytes, err)
	}
	// Terminate this single distro so /etc/wsl.conf takes effect on next start (never --shutdown).
	if tOut, tErr, termErr := d.commander().Run(ctx, "--terminate", distroName); termErr != nil && stderr != nil {
		fmt.Fprintf(stderr, "warning: wsl --terminate %s failed after configuring /etc/wsl.conf: %v\n", distroName, formatWSLError("wsl --terminate", tOut, tErr, termErr))
	}
	return nil
}
