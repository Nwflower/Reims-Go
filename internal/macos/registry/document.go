package registry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/Nwflower/reims-go/pkg/atomicfile"
	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

// publish edits the original text where possible, including comments, spelling
// and order. For structural changes outside the editor's subset, encode the
// entire open document (never a projection onto the fields we know).
func publish(ctx context.Context, path string, raw []byte, doc map[string]any) error {
	encoded, err := toml.Marshal(doc)
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	var want map[string]any
	if err := toml.Unmarshal(encoded, &want); err != nil {
		return fmt.Errorf("verify %s: %w", path, err)
	}
	if len(raw) > 0 {
		source := raw
		if filepath.Base(path) == "vm.toml" {
			source = quoteLargeECID(raw)
		}
		var old map[string]any
		if err := toml.Unmarshal(source, &old); err != nil {
			return err
		}
		var edited []byte
		if filepath.Base(path) == "vms.toml" {
			edited = editRegistry(raw, old, want)
		} else {
			edited = editFields(source, old, want)
		}
		var check map[string]any
		if edited != nil && toml.Unmarshal(edited, &check) == nil && reflect.DeepEqual(check, want) {
			encoded = edited
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if bytes.Equal(raw, encoded) {
		return nil
	}
	// Like ctl, keep symlinks to user-managed configuration files intact.
	if _, err := os.Lstat(path); err == nil {
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return atomicfile.Write(path, encoded, 0600)
}

func keyParts(n *unstable.Node) []string {
	var parts []string
	for it := n.Key(); it.Next(); {
		parts = append(parts, string(it.Node().Data))
	}
	return parts
}

func lineStart(raw []byte, n *unstable.Node) int {
	return 1 + bytes.LastIndexByte(raw[:n.Child().Raw.Offset], '\n')
}

// Keep each [[vm]] block, including any nested tables, with its own name as
// rows move. A registry with inline vm = [...] uses the general TOML encoder.
func editRegistry(raw []byte, old, want map[string]any) []byte {
	var p unstable.Parser
	p.Reset(raw)
	var starts []int
	end := len(raw)
	for p.NextExpression() {
		n := p.Expression()
		if n.Kind != unstable.ArrayTable && n.Kind != unstable.Table {
			continue
		}
		keys := keyParts(n)
		if n.Kind == unstable.ArrayTable && slices.Equal(keys, []string{"vm"}) {
			starts = append(starts, lineStart(raw, n))
		} else if len(starts) > 0 && keys[0] != "vm" {
			end = lineStart(raw, n)
			break
		}
	}
	rows, _ := old["vm"].([]any)
	if len(starts) != len(rows) || p.Error() != nil || len(rows) == 0 && old["vm"] != nil {
		return nil
	}
	starts = append(starts, end)
	type block struct {
		data   []byte
		fields map[string]any
	}
	byName := map[string]block{}
	for i, item := range rows {
		fields := item.(map[string]any)
		byName[fields["name"].(string)] = block{raw[starts[i]:starts[i+1]], fields}
	}
	var out bytes.Buffer
	out.Write(raw[:starts[0]])
	updated, _ := want["vm"].([]any)
	if len(updated) == 0 {
		out.WriteString("vm = []\n")
	}
	for _, item := range updated {
		row := item.(map[string]any)
		oldBlock, ok := byName[row["name"].(string)]
		data := oldBlock.data
		if ok && !reflect.DeepEqual(row, oldBlock.fields) {
			// Only the directory can change on an existing row. Keep comments
			// and the original spelling of its extension fields on relocation.
			headerEnd := bytes.IndexByte(data, '\n') + 1
			body := editFields(data[headerEnd:], oldBlock.fields, row)
			data = append(bytes.Clone(data[:headerEnd]), body...)
		} else if !ok {
			var err error
			data, err = toml.Marshal(map[string]any{"vm": []any{row}})
			if err != nil {
				return nil
			}
		}
		if out.Len() > 0 && !bytes.HasSuffix(out.Bytes(), []byte("\n")) {
			out.WriteByte('\n')
		}
		out.Write(data)
	}
	if !bytes.HasSuffix(out.Bytes(), []byte("\n")) {
		out.WriteByte('\n')
	}
	out.Write(raw[end:])
	return out.Bytes()
}

// editFields splices changed assignments in the root and single-level tables.
// It never interprets strings as TOML syntax. Reparse and compare in publish
// before accepting any candidate, including for dotted keys or table arrays.
func editFields(raw []byte, old, want map[string]any) []byte {
	if reflect.DeepEqual(old, want) {
		return raw
	}
	var p unstable.Parser
	p.Reset(raw)
	var out bytes.Buffer
	at := 0
	before, after := old, want
	add := func(end int) bool {
		out.Write(raw[at:end])
		at = end
		extra := map[string]any{}
		for k, v := range after {
			if _, ok := before[k]; !ok {
				extra[k] = v
			}
		}
		if len(extra) > 0 {
			b, err := toml.Marshal(extra)
			if err != nil {
				return false
			}
			if end > 0 && raw[end-1] != '\n' {
				out.WriteByte('\n')
			}
			out.Write(b)
		}
		return true
	}
	for p.NextExpression() {
		n := p.Expression()
		keys := keyParts(n)
		if n.Kind != unstable.KeyValue {
			if !add(lineStart(raw, n)) {
				return nil
			}
			before, after = nil, nil
			if n.Kind == unstable.Table && len(keys) == 1 {
				before, _ = old[keys[0]].(map[string]any)
				after, _ = want[keys[0]].(map[string]any)
			}
			continue
		}
		if before == nil || len(keys) != 1 {
			continue
		}
		k := keys[0]
		v, exists := after[k]
		if reflect.DeepEqual(before[k], v) {
			continue
		}
		start := int(n.Raw.Offset)
		end := start + int(n.Raw.Length)
		out.Write(raw[at:start])
		at = end
		if !exists {
			continue
		}
		var b bytes.Buffer
		if err := toml.NewEncoder(&b).SetTablesInline(true).Encode(map[string]any{"v": v}); err != nil {
			return nil
		}
		_, val, ok := strings.Cut(b.String(), " = ")
		if !ok {
			return nil
		}
		key := n.Value().Next()
		eq := int(key.Raw.Offset + key.Raw.Length)
		for eq < end && (raw[eq] == ' ' || raw[eq] == '\t' || raw[eq] == '=') {
			eq++
		}
		out.Write(raw[start:eq])
		out.WriteString(strings.TrimSpace(val))
	}
	if p.Error() != nil || !add(len(raw)) {
		return nil
	}
	return out.Bytes()
}
