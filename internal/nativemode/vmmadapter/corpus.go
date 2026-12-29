package vmmadapter

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/Nwflower/reims-go/internal/linux/vmmdriver"
)

// CorpusSchemaVersion identifies the shared v1.5 wire contract fixture schema
// aligned with reims-vmm vmm-core/src/control/{events,wire}.rs.
const CorpusSchemaVersion = "reims.control.v1_5.corpus"

// CorpusHeader is line 1 of a versioned Control Plane v1.5 event corpus.
type CorpusHeader struct {
	Schema         string `json:"schema"`
	Version        string `json:"version"`
	EngineContract string `json:"engine_contract"`
}

// CorpusEntry represents one named wire frame inside a v1.5 event corpus.
type CorpusEntry struct {
	Case string          `json:"case"`
	Line json.RawMessage `json:"line"`
}

// ParseCorpus parses and validates a versioned Control Plane v1.5 JSONL corpus,
// returning entries indexed by case name in deterministic slice order.
func ParseCorpus(r io.Reader) (CorpusHeader, []CorpusEntry, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 8192), 256*1024)

	var header CorpusHeader
	var entries []CorpusEntry
	lineNo := 0
	for sc.Scan() {
		lineNo++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		if header.Schema == "" {
			if err := json.Unmarshal([]byte(raw), &header); err != nil {
				return CorpusHeader{}, nil, fmt.Errorf("corpus line %d header: %w", lineNo, err)
			}
			if header.Schema != CorpusSchemaVersion {
				return CorpusHeader{}, nil, fmt.Errorf("unexpected corpus schema %q (want %q)", header.Schema, CorpusSchemaVersion)
			}
			continue
		}
		var entry CorpusEntry
		if err := json.Unmarshal([]byte(raw), &entry); err != nil {
			return CorpusHeader{}, nil, fmt.Errorf("corpus line %d entry: %w", lineNo, err)
		}
		if strings.TrimSpace(entry.Case) == "" || len(entry.Line) == 0 {
			return CorpusHeader{}, nil, fmt.Errorf("corpus line %d missing case or line payload", lineNo)
		}
		if err := ValidateWireLine(entry.Line); err != nil {
			return CorpusHeader{}, nil, fmt.Errorf("corpus line %d (%s): %w", lineNo, entry.Case, err)
		}
		entries = append(entries, entry)
	}
	if err := sc.Err(); err != nil {
		return CorpusHeader{}, nil, err
	}
	if header.Schema == "" {
		return CorpusHeader{}, nil, fmt.Errorf("empty corpus: missing header")
	}
	return header, entries, nil
}

// ValidateWireLine verifies that a single raw Control Plane v1.5 JSON line
// decodes cleanly into either a valid JSON-RPC response (with result or
// structured error) or a recognized event with required fields (P2-1).
func ValidateWireLine(raw []byte) error {
	var envelope struct {
		ID     uint64          `json:"id"`
		Event  string          `json:"event"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return fmt.Errorf("invalid JSON line: %w", err)
	}
	if envelope.ID > 0 {
		hasResult := len(envelope.Result) > 0 && strings.TrimSpace(string(envelope.Result)) != "null"
		hasError := envelope.Error != nil && (strings.TrimSpace(envelope.Error.Code) != "" || strings.TrimSpace(envelope.Error.Message) != "")
		if !hasResult && !hasError {
			return fmt.Errorf("JSON-RPC response id=%d missing both result and error", envelope.ID)
		}
		if hasResult {
			var obj map[string]any
			if err := json.Unmarshal(envelope.Result, &obj); err != nil || len(obj) == 0 {
				return fmt.Errorf("JSON-RPC response id=%d result must be a non-empty JSON object", envelope.ID)
			}
		}
		return nil
	}
	switch envelope.Event {
	case "ready":
		var ev vmmdriver.ReadyEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			return fmt.Errorf("decode ready: %w", err)
		}
		if ev.Protocol != vmmdriver.ControlProtocolVersion {
			return fmt.Errorf("ready protocol=%d, want %d", ev.Protocol, vmmdriver.ControlProtocolVersion)
		}
		return nil
	case "display.window_state":
		var ev vmmdriver.ControlEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			return fmt.Errorf("decode display.window_state: %w", err)
		}
		if ev.WindowGen == 0 {
			return fmt.Errorf("display.window_state requires positive window_gen")
		}
		return nil
	case "display.first_frame":
		var ev vmmdriver.ControlEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			return fmt.Errorf("decode display.first_frame: %w", err)
		}
		if ev.Width <= 0 || ev.Height <= 0 || ev.FrameCount < 1 {
			return fmt.Errorf("display.first_frame requires positive width/height/frame_count")
		}
		return nil
	case "input.hotkey":
		var ev vmmdriver.ControlEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			return fmt.Errorf("decode input.hotkey: %w", err)
		}
		if strings.TrimSpace(ev.Action) == "" || strings.TrimSpace(ev.Hotkey) == "" {
			return fmt.Errorf("input.hotkey requires non-empty action and hotkey")
		}
		return nil
	case "state":
		var ev vmmdriver.ControlEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			return fmt.Errorf("decode state: %w", err)
		}
		if strings.TrimSpace(ev.State) == "" {
			return fmt.Errorf("state event requires non-empty state")
		}
		return nil
	default:
		return fmt.Errorf("unrecognized wire line (id=0, event=%q)", envelope.Event)
	}
}
