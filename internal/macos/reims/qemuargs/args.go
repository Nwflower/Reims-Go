package qemuargs

import (
	"strings"

	"github.com/Nwflower/reims-go/internal/i18n"
)

func networkError(key string, cause error) error {
	return i18n.NewCodedError(i18n.EnUS, "E_NETWORK_"+strings.ToUpper(key), "network.err."+key, nil, cause)
}

// ShellArgs 按上游 shlex 规则拆分参数，也支持 command 输出的注释与续行。
// 完整命令可能包含 OSK，调用方不得记录输入或错误参数。
func ShellArgs(s string) ([]string, error) {
	var args []string
	var word strings.Builder
	var quote byte
	started := false
	flush := func() {
		if started {
			args = append(args, word.String())
			word.Reset()
			started = false
		}
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			} else {
				word.WriteByte(c)
			}
			continue
		}
		if c == '\\' && i+1 < len(s) {
			next := s[i+1]
			if next == '\n' {
				i++
				continue
			}
			if quote == 0 || strings.ContainsRune("\"\\$`", rune(next)) {
				word.WriteByte(next)
				started = true
				i++
				continue
			}
		}
		if quote == '"' {
			if c == '"' {
				quote = 0
			} else {
				word.WriteByte(c)
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			started = true
			continue
		}
		if c == '#' && !started {
			for i < len(s) && s[i] != '\n' {
				i++
			}
			continue
		}
		if strings.ContainsRune(" \t\r\n", rune(c)) {
			flush()
			continue
		}
		if c == '\\' && i == len(s)-1 {
			return nil, networkError("args_escape", nil)
		}
		word.WriteByte(c)
		started = true
	}
	if quote != 0 {
		return nil, networkError("args_quote", nil)
	}
	flush()
	return args, nil
}

func JoinShellArgs(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		if arg != "" && !strings.ContainsAny(arg, " \t\r\n'\"\\#$`;|&()<>") {
			quoted[i] = arg
		} else {
			quoted[i] = "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
		}
	}
	return strings.Join(quoted, " ")
}

func Fields(s string) []string {
	return strings.Split(strings.ReplaceAll(s, ",,", "\x00"), ",")
}

func Field(s, key string) string {
	var value string
	found := false
	for _, part := range Fields(s) {
		if strings.HasPrefix(part, key+"=") {
			if found {
				return "\x00duplicate"
			}
			found = true
			value = strings.ReplaceAll(strings.TrimPrefix(part, key+"="), "\x00", ",")
		}
	}
	return value
}
