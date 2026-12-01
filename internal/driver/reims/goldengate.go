package reims

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

const CustomOpenCoreMetaFileName = ".reims-go-custom-opencore.json"

type CustomOpenCoreMeta struct {
	Schema             int    `json:"schema"`
	Kind               string `json:"kind"`
	Build              string `json:"build,omitempty"`
	LockedOpenCore     bool   `json:"locked_opencore"`
	ReimsKextsInjected bool   `json:"reims_kexts_injected"`
	DonorVM            string `json:"donor_vm,omitempty"`
	SourceIPSW         string `json:"source_ipsw,omitempty"`
	CreatedAt          string `json:"created_at,omitempty"`
}

func ReadCustomOpenCoreMeta(vmDir string) (*CustomOpenCoreMeta, error) {
	path := filepath.Join(vmDir, CustomOpenCoreMetaFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var meta CustomOpenCoreMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, fmt.Errorf("read custom OpenCore metadata %q: %w", path, err)
	}
	return &meta, nil
}

func WriteCustomOpenCoreMeta(vmDir string, meta CustomOpenCoreMeta) (err error) {
	if vmDir == "" {
		return fmt.Errorf("VM directory is required for custom OpenCore metadata")
	}
	tmp, err := os.CreateTemp(vmDir, CustomOpenCoreMetaFileName+".*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(tmp.Name()))
		}
	}()
	encoder := json.NewEncoder(tmp)
	encoder.SetIndent("", "  ")
	err = encoder.Encode(meta)
	if err == nil {
		err = tmp.Sync()
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(vmDir, CustomOpenCoreMetaFileName))
}

func HasLockedOpenCore(vmDir string) bool {
	if vmDir == "" {
		return false
	}
	meta, err := ReadCustomOpenCoreMeta(vmDir)
	return err == nil && meta.LockedOpenCore
}

type DonorSessionOpts struct {
	SessionDir       string
	QMPSocketPath    string
	TempOVMFVarsPath string
	TempOpenCorePath string
	TargetDiskPath   string
	TargetDiskFormat string
	SSHHostPort      int
	Headless         bool
}

// DonorQMPSocketPath returns the path used when no short override is supplied.
func DonorQMPSocketPath(sessionDir string) (string, error) {
	socket := filepath.Join(sessionDir, "qmp.sock")
	if len(socket) <= 100 {
		return socket, nil
	}
	digest := sha256.Sum256([]byte(sessionDir))
	name := fmt.Sprintf("reims-gg-%x.sock", digest[:16])
	dir, err := filepath.Abs(os.TempDir())
	if err != nil {
		return "", err
	}
	socket = filepath.Join(dir, name)
	if len(socket) > 100 {
		if cache, err := os.UserCacheDir(); err == nil {
			if info, err := os.Stat(cache); err == nil && info.IsDir() {
				socket = filepath.Join(cache, name)
			}
		}
	}
	if len(socket) > 100 {
		socket = filepath.Join(filepath.VolumeName(dir)+string(os.PathSeparator), name)
	}
	if len(socket) > 100 {
		return "", fmt.Errorf("no short directory for the donor QMP socket")
	}
	return socket, nil
}

// PrepareDonorTempOVMFVars makes a writable copy in the existing session directory.
func PrepareDonorTempOVMFVars(donorVMDir, sessionDir string) (string, error) {
	const name = "OVMF_VARS.fd"
	if donorVMDir == "" || sessionDir == "" {
		return "", fmt.Errorf("donor VM directory and session directory are required")
	}
	data, err := os.ReadFile(filepath.Join(donorVMDir, name))
	if err != nil {
		return "", err
	}
	path := filepath.Join(sessionDir, name)
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, writeErr := dst.Write(data)
	if err := errors.Join(writeErr, dst.Close()); err != nil {
		return "", errors.Join(err, os.Remove(path))
	}
	return path, nil
}

// BuildDonorSessionCommand adapts reims-ctl's x86-64 QEMU invocation for a
// temporary donor session with a persistent target disk.
func BuildDonorSessionCommand(ctlCommandScript string, opts DonorSessionOpts) (qemuExe string, args []string, envOverrides map[string]string, unsetEnv []string, err error) {
	if opts.SessionDir == "" || opts.TempOVMFVarsPath == "" || opts.TargetDiskPath == "" {
		return "", nil, nil, nil, fmt.Errorf("session directory, temporary OVMF_VARS path and target disk path are required")
	}
	if opts.SSHHostPort < 0 || opts.SSHHostPort > 65535 {
		return "", nil, nil, nil, fmt.Errorf("invalid SSH host port %d", opts.SSHHostPort)
	}
	if sameDonorPath(opts.TargetDiskPath, opts.TempOVMFVarsPath) {
		return "", nil, nil, nil, fmt.Errorf("target disk and temporary OVMF_VARS paths must differ")
	}
	if opts.TempOpenCorePath != "" && (sameDonorPath(opts.TempOpenCorePath, opts.TargetDiskPath) || sameDonorPath(opts.TempOpenCorePath, opts.TempOVMFVarsPath)) {
		return "", nil, nil, nil, fmt.Errorf("temporary OpenCore path must differ from the target disk and temporary OVMF_VARS paths")
	}
	command, env, unsetEnv, err := ParseCommandScript(ctlCommandScript)
	if err != nil {
		return "", nil, nil, nil, err
	}
	socket := opts.QMPSocketPath
	if socket == "" || len(socket) > 100 {
		socket, err = DonorQMPSocketPath(opts.SessionDir)
		if err != nil {
			return "", nil, nil, nil, err
		}
	}
	var occupied [6]bool // ich9-ahci provides six SATA ports.
	var hasDisk, hasOpenCore, hasVars, hasSSH bool
	result := make([]string, 0, len(command)+10)
	for i := 1; i < len(command); i++ {
		arg := command[i]
		flag := arg
		if strings.HasPrefix(arg, "--") {
			flag = arg[1:]
		}
		option, _, _ := strings.Cut(flag, "=")
		switch option {
		case "-hda", "-hdb", "-hdc", "-hdd", "-blockdev":
			return "", nil, nil, nil, fmt.Errorf("donor disk option %s cannot be isolated with a snapshot", option)
		}
		switch flag {
		case "-snapshot":
			return "", nil, nil, nil, fmt.Errorf("global -snapshot would prevent persistent target disk writes")
		case "-pidfile", "-qmp", "-serial", "-drive", "-device", "-netdev":
			if i+1 == len(command) || command[i+1] == "" || strings.HasPrefix(command[i+1], "-") {
				return "", nil, nil, nil, fmt.Errorf("missing value for %s in donor command", arg)
			}
		default:
			result = append(result, arg)
			continue
		}
		i++
		value := command[i]
		switch flag {
		case "-pidfile", "-qmp", "-serial":
			continue
		case "-drive":
			options := splitDonorOptions(value)
			id, _ := donorOption(options, "id")
			file, fileIndex := donorOption(options, "file")
			file = strings.ReplaceAll(file, ",,", ",")
			if opts.TempOpenCorePath != "" && file != "" && sameDonorPath(opts.TempOpenCorePath, file) {
				return "", nil, nil, nil, fmt.Errorf("temporary OpenCore path must differ from donor drive %q", file)
			}
			if id == "reimstools" || id == "reimshelp" {
				continue
			}
			if id == "installer" {
				return "", nil, nil, nil, fmt.Errorf("donor command has an attached installer")
			}
			if id == "ggtarget" {
				return "", nil, nil, nil, fmt.Errorf("donor command already uses drive id ggtarget")
			}
			if file != "" {
				if sameDonorPath(opts.TargetDiskPath, file) || sameDonorPath(opts.TempOVMFVarsPath, file) {
					return "", nil, nil, nil, fmt.Errorf("session paths must differ from donor drive %q", file)
				}
			}
			bus, _ := donorOption(options, "if")
			tempVars := bus == "pflash" && strings.EqualFold(file[strings.LastIndexAny(file, "/\\")+1:], "OVMF_VARS.fd")
			if tempVars {
				hasVars = true
				options[fileIndex] = "file=" + escapeDonorOption(opts.TempOVMFVarsPath)
			}
			hasDisk = hasDisk || id == "disk"
			hasOpenCore = hasOpenCore || id == "opencore"
			if id == "opencore" && opts.TempOpenCorePath != "" {
				if file == "" {
					return "", nil, nil, nil, fmt.Errorf("donor OpenCore drive must specify a file")
				}
				options[fileIndex] = "file=" + escapeDonorOption(opts.TempOpenCorePath)
			}
			readonly, _ := donorOption(options, "readonly")
			if readonly != "on" && !tempVars {
				options = slices.DeleteFunc(options, func(option string) bool {
					return strings.HasPrefix(option, "snapshot=")
				})
				options = append(options, "snapshot=on")
			}
			value = strings.Join(options, ",")
		case "-device":
			options := splitDonorOptions(value)
			id, _ := donorOption(options, "id")
			if id == "installer" {
				return "", nil, nil, nil, fmt.Errorf("donor command has an attached installer")
			}
			if id == "reimstools-dev" || id == "reimshelp-dev" {
				continue
			}
			bus, _ := donorOption(options, "bus")
			if port, ok := strings.CutPrefix(bus, "sata."); ok {
				if n, err := strconv.Atoi(port); err == nil && n >= 0 && n < len(occupied) {
					occupied[n] = true
				}
			}
		case "-netdev":
			options := splitDonorOptions(value)
			id, _ := donorOption(options, "id")
			if options[0] == "user" && id == "net0" {
				options = slices.DeleteFunc(options, func(option string) bool {
					return strings.HasPrefix(option, "hostfwd=")
				})
				if opts.SSHHostPort > 0 {
					hasSSH = true
					options = append(options, fmt.Sprintf("hostfwd=tcp:127.0.0.1:%d-:22", opts.SSHHostPort))
				}
				value = strings.Join(options, ",")
			}
		}
		result = append(result, arg, value)
	}
	if !hasDisk || !hasOpenCore || !hasVars {
		return "", nil, nil, nil, fmt.Errorf("donor command must contain disk, opencore and OVMF_VARS.fd drives")
	}
	if opts.SSHHostPort > 0 && !hasSSH {
		return "", nil, nil, nil, fmt.Errorf("donor command has no user-mode net0 for SSH forwarding")
	}
	port := slices.Index(occupied[3:], false)
	if port >= 0 {
		port += 3
	} else {
		port = slices.Index(occupied[:3], false)
		if port < 0 {
			return "", nil, nil, nil, fmt.Errorf("donor command has no unused SATA port")
		}
	}
	format := opts.TargetDiskFormat
	if format == "" {
		format = "qcow2"
	}
	result = append(result,
		"-pidfile", filepath.Join(opts.SessionDir, "qemu.pid"),
		"-qmp", "unix:"+escapeDonorOption(socket)+",server=on,wait=off",
		"-serial", "file:"+filepath.Join(opts.SessionDir, "serial.log"),
		"-drive", fmt.Sprintf("id=ggtarget,if=none,format=%s,file=%s,snapshot=off", escapeDonorOption(format), escapeDonorOption(opts.TargetDiskPath)),
		"-device", fmt.Sprintf("ide-hd,bus=sata.%d,drive=ggtarget", port),
	)
	if opts.Headless {
		const window = "REIMS_VGPU_WINDOW"
		maps.DeleteFunc(env, func(name, _ string) bool { return sameEnvName(name, window) })
		unsetEnv = slices.DeleteFunc(unsetEnv, func(name string) bool { return sameEnvName(name, window) })
		env[window] = "0"
	}
	return command[0], result, env, unsetEnv, nil
}

func sameDonorPath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	return a == b || runtime.GOOS == "windows" && strings.EqualFold(a, b)
}

func escapeDonorOption(value string) string {
	return strings.ReplaceAll(value, ",", ",,")
}

func donorOption(options []string, key string) (string, int) {
	for i := len(options) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(options[i], key+"="); ok {
			return value, i
		}
	}
	return "", -1
}

func splitDonorOptions(value string) []string {
	var options []string
	start := 0
	for i := 0; i < len(value); i++ {
		if value[i] != ',' {
			continue
		}
		if i+1 < len(value) && value[i+1] == ',' {
			i++ // A doubled comma belongs to the option value.
			continue
		}
		options = append(options, value[start:i])
		start = i + 1
	}
	return append(options, value[start:])
}

// ParseCommandScript reads the environment changes and literal argv emitted by reims-ctl command.
func ParseCommandScript(script string) (argv []string, setEnv map[string]string, unsetEnv []string, err error) {
	setEnv = make(map[string]string)
	for rest := strings.ReplaceAll(script, "\r\n", "\n"); rest != ""; {
		words, next, err := splitDonorShellLine(rest)
		if err != nil {
			return nil, nil, nil, err
		}
		rest = next
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "export":
			if len(words) != 2 {
				return nil, nil, nil, fmt.Errorf("invalid export in command script")
			}
			key, value, ok := strings.Cut(words[1], "=")
			if !ok || !validEnvName(key) {
				return nil, nil, nil, fmt.Errorf("invalid export in command script")
			}
			for name := range setEnv {
				if sameEnvName(name, key) {
					delete(setEnv, name)
				}
			}
			unsetEnv = slices.DeleteFunc(unsetEnv, func(name string) bool { return sameEnvName(name, key) })
			setEnv[key] = value
		case "unset":
			if len(words) == 1 {
				return nil, nil, nil, fmt.Errorf("missing variable name after unset in command script")
			}
			for _, key := range words[1:] {
				if !validEnvName(key) {
					return nil, nil, nil, fmt.Errorf("invalid unset in command script")
				}
				for name := range setEnv {
					if sameEnvName(name, key) {
						delete(setEnv, name)
					}
				}
				if !slices.ContainsFunc(unsetEnv, func(name string) bool { return sameEnvName(name, key) }) {
					unsetEnv = append(unsetEnv, key)
				}
			}
		case "exec":
			if len(words) < 2 || words[1] == "" {
				return nil, nil, nil, fmt.Errorf("missing executable after exec in command script")
			}
			return words[1:], setEnv, unsetEnv, nil
		}
	}
	return nil, nil, nil, fmt.Errorf("missing exec in command script")
}

// ApplyEnvChanges returns a child environment with the given variables set or removed.
func ApplyEnvChanges(base []string, setEnv map[string]string, unsetEnv []string) []string {
	env := make([]string, 0, len(base)+len(setEnv))
nextEntry:
	for _, entry := range base {
		// Windows drive working-directory entries begin with '=' and have no override.
		key, _, _ := strings.Cut(entry, "=")
		if slices.ContainsFunc(unsetEnv, func(name string) bool { return sameEnvName(name, key) }) {
			continue
		}
		for name := range setEnv {
			if sameEnvName(name, key) {
				continue nextEntry
			}
		}
		env = append(env, entry)
	}
	for key, value := range setEnv {
		env = append(env, key+"="+value)
	}
	return env
}

func sameEnvName(a, b string) bool {
	return a == b || runtime.GOOS == "windows" && strings.EqualFold(a, b)
}

func validEnvName(name string) bool {
	return name != "" && strings.IndexFunc(name[:1], func(c rune) bool { return c >= '0' && c <= '9' }) == -1 &&
		strings.IndexFunc(name, func(c rune) bool {
			return c != '_' && !(c >= 'A' && c <= 'Z') && !(c >= 'a' && c <= 'z') && !(c >= '0' && c <= '9')
		}) == -1
}

// splitDonorShellLine reads the literal shell words emitted by reims-ctl,
// including adjacent quoted fragments and backslash-newline continuations.
func splitDonorShellLine(line string) ([]string, string, error) {
	var words []string
	var word strings.Builder
	var quote byte
	started := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == '\\' && quote != '\'' {
			if i+1 == len(line) {
				return nil, "", fmt.Errorf("unfinished escape in donor command script")
			}
			next := line[i+1]
			switch {
			case next == '\n':
				i++
				continue
			case quote == 0 || strings.ContainsRune("\"\\$\x60", rune(next)):
				word.WriteByte(next)
				started = true
				i++
				continue
			}
		}
		if quote != 0 {
			if c == quote {
				quote = 0
			} else {
				word.WriteByte(c)
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			started = true
		case ' ', '\t', '\n':
			if started {
				words = append(words, word.String())
				word.Reset()
				started = false
			}
			if c == '\n' {
				return words, line[i+1:], nil
			}
		case '#':
			if !started {
				_, rest, _ := strings.Cut(line[i:], "\n")
				return words, rest, nil
			}
			word.WriteByte(c)
		default:
			word.WriteByte(c)
			started = true
		}
	}
	if quote != 0 {
		return nil, "", fmt.Errorf("unterminated quote in donor command script")
	}
	if started {
		words = append(words, word.String())
	}
	return words, "", nil
}
