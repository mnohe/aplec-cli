package logs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

type fileState struct {
	info       os.FileInfo
	offset     int64
	pending    []byte
	dropping   bool
	boundary   []byte
	generation int
	lastError  string
}

func (s *fileState) read(ctx context.Context, src source, initial, follow bool, tail int, verbose bool) []Event {
	var result []Event
	appendEvent := func(e Event) {
		if !visible(Options{Verbose: verbose}, e) {
			return
		}
		result = append(result, e)
		if initial && len(result) > tail+32 {
			var diagnostics, regular []Event
			for _, event := range result {
				if event.Kind == "diagnostic" {
					diagnostics = append(diagnostics, event)
				} else {
					regular = append(regular, event)
				}
			}
			if len(regular) > tail {
				regular = regular[len(regular)-tail:]
			}
			if len(diagnostics) > 32 {
				diagnostics = diagnostics[len(diagnostics)-32:]
			}
			result = append(regular, diagnostics...)
		}
	}
	fail := func(message string) {
		if message != s.lastError {
			appendEvent(diagnostic(src.base, "error", message))
			s.lastError = message
		}
	}
	info, err := os.Lstat(src.base.SourcePath)
	if err != nil {
		fail("read output: " + err.Error())
		return result
	}
	if !info.Mode().IsRegular() {
		fail("output is linked or not a regular file")
		return result
	}
	f, err := os.Open(src.base.SourcePath)
	if err != nil {
		fail("open output: " + err.Error())
		return result
	}
	defer f.Close()
	if s.lastError != "" {
		appendEvent(diagnostic(src.base, "info", "output source is readable again"))
		s.lastError = ""
	}
	reset := s.info != nil && (!os.SameFile(s.info, info) || info.Size() < s.offset || info.Size() == s.offset && !info.ModTime().Equal(s.info.ModTime()))
	if !reset && s.offset > 0 && len(s.boundary) > 0 {
		old := make([]byte, len(s.boundary))
		n, _ := f.ReadAt(old, s.offset-int64(len(old)))
		reset = n != len(old) || string(old) != string(s.boundary)
	}
	if reset {
		s.offset = 0
		s.pending = nil
		s.dropping = false
		s.boundary = nil
		s.generation++
		appendEvent(diagnostic(src.base, "warning", "output was truncated or replaced; reading new generation from its beginning"))
	}
	s.info = info
	if initial && tail == 0 {
		s.offset = info.Size()
		s.pending = nil
		if s.offset > 0 {
			last := []byte{0}
			_, _ = f.ReadAt(last, s.offset-1)
			s.dropping = last[0] != '\n'
		}
		s.remember(f)
		return result
	}
	budget := int64(pollBudget)
	if initial {
		budget = maxInitialBytes
		if info.Size() > budget {
			s.offset = info.Size() - budget
			s.dropping = true
			appendEvent(diagnostic(src.base, "warning", "initial output scan limited to last 2MiB; complete evidence remains at source"))
		}
	}
	if _, err = f.Seek(s.offset, io.SeekStart); err != nil {
		fail("seek output: " + err.Error())
		return result
	}
	buffer := make([]byte, 4096)
	read := int64(0)
	for read < budget && ctx.Err() == nil {
		chunk := buffer
		if int64(len(chunk)) > budget-read {
			chunk = chunk[:budget-read]
		}
		n, readErr := f.Read(chunk)
		if n > 0 {
			for _, b := range chunk[:n] {
				s.offset++
				if s.dropping {
					if b == '\n' {
						s.dropping = false
					}
					continue
				}
				if b == '\n' {
					raw := string(s.pending)
					at := s.offset - int64(len(s.pending)) - 1
					s.pending = nil
					for _, e := range decode(src, raw, at, s.generation, false) {
						appendEvent(e)
					}
				} else {
					s.pending = append(s.pending, b)
					if len(s.pending) > MaxLineBytes {
						s.pending = nil
						s.dropping = true
						e := diagnostic(src.base, "error", fmt.Sprintf("output line exceeds %d bytes; remainder discarded until newline", MaxLineBytes))
						e.Offset = s.offset
						appendEvent(e)
					}
				}
			}
			read += int64(n)
		}
		if readErr != nil {
			if readErr != io.EOF {
				fail("read output: " + readErr.Error())
			}
			break
		}
	}
	if (!follow || src.terminal) && len(s.pending) > 0 && s.offset >= info.Size() {
		for _, e := range decode(src, string(s.pending), s.offset-int64(len(s.pending)), s.generation, true) {
			appendEvent(e)
			if e.Kind == "provider.malformed" {
				d := diagnostic(e, "error", fmt.Sprintf("malformed provider output at byte %d; inspect retained source", e.Offset))
				appendEvent(d)
			}
		}
		s.pending = nil
	}
	s.remember(f)
	return result
}
func (s *fileState) remember(f *os.File) {
	length := s.offset
	if length > 64 {
		length = 64
	}
	s.boundary = make([]byte, length)
	n, _ := f.ReadAt(s.boundary, s.offset-length)
	s.boundary = s.boundary[:n]
}
func stringField(m map[string]any, key string) string { v, _ := m[key].(string); return v }
func objectField(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}
func short(value any) string {
	if value == nil {
		return ""
	}
	s, ok := value.(string)
	if !ok {
		raw, _ := json.Marshal(value)
		s = string(raw)
	}
	if len(s) > 2048 {
		s = s[:2048] + " [detail truncated; inspect raw source]"
	}
	return s
}
func decode(src source, raw string, offset int64, generation int, partial bool) []Event {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	e := src.base
	e.Offset = offset
	e.Generation = generation
	e.Partial = partial
	e.Raw = raw
	e.Timestamp = ""
	e.Level = "info"
	if !src.json {
		e.Kind = src.base.Kind
		e.Message = raw
		if e.Kind == "provider.stderr" {
			e.Level = "error"
		}
		if strings.Contains(strings.ToLower(raw), "error") || strings.Contains(strings.ToLower(raw), "denied") || strings.Contains(strings.ToLower(raw), "failed") || strings.Contains(strings.ToLower(raw), "timeout") {
			e.Level = "error"
		}
		if partial {
			e.Message += " [unterminated line]"
		}
		return []Event{e}
	}
	var value map[string]any
	if err := json.Unmarshal([]byte(raw), &value); err != nil || value == nil {
		e.Kind = "provider.malformed"
		e.Level = "error"
		e.Message = "malformed provider event: " + short(raw)
		if partial {
			e.Message += " [unterminated line]"
		}
		return []Event{e}
	}
	e.Timestamp = stringField(value, "timestamp")
	if e.Timestamp == "" {
		e.Timestamp = stringField(value, "at")
	}
	typ := stringField(value, "type")
	e.Kind = src.base.Provider + "." + typ
	switch typ {
	case "error", "turn.failed":
		e.Level = "error"
		e.Message = "provider failure: " + short(value)
	case "turn.completed":
		e.Message = "provider execution finished; task completion requires canonical history"
	case "thread.started":
		e.Message = "provider conversation started"
	case "result":
		subtype := stringField(value, "subtype")
		failed, _ := value["is_error"].(bool)
		e.Message = "provider execution result " + subtype + ": " + short(value["result"])
		if outcome := objectField(value, "structured_output"); outcome != nil {
			e.Message += "; reported " + stringField(outcome, "outcome") + ": " + stringField(outcome, "summary")
		}
		if failed || subtype != "success" {
			e.Level = "error"
		}
		e.Message += " (not canonical task completion)"
	case "item.started", "item.completed", "item.updated":
		item := objectField(value, "item")
		kind := stringField(item, "type")
		e.Kind = "codex." + kind
		e.Message = kind + ": " + short(item["text"])
		if kind == "command_execution" {
			e.Message = "command: " + stringField(item, "command")
			if output := short(item["aggregated_output"]); output != "" {
				e.Message += "; output: " + output
			}
			if exit, ok := item["exit_code"].(float64); ok {
				e.Message += fmt.Sprintf("; exit=%g", exit)
				if exit != 0 {
					e.Level = "error"
				}
			}
		}
		if kind == "mcp_tool_call" {
			e.Message = "tool " + stringField(item, "server") + "/" + stringField(item, "tool") + ": " + short(item["result"])
		}
		if stringField(item, "status") == "failed" || item["error"] != nil {
			e.Level = "error"
			e.Message += "; " + short(item["error"])
		}
	case "assistant", "user":
		message := objectField(value, "message")
		content, ok := message["content"].([]any)
		if !ok {
			e.Message = short(message["content"])
			break
		}
		var out []Event
		for _, block := range content {
			item, ok := block.(map[string]any)
			if !ok {
				continue
			}
			part := e
			kind := stringField(item, "type")
			part.Kind = "claude." + kind
			switch kind {
			case "text", "thinking":
				part.Message = stringField(item, kind)
			case "tool_use":
				part.Message = "tool " + stringField(item, "name") + ": " + short(item["input"])
			case "tool_result":
				part.Message = "tool result: " + short(item["content"])
				if failed, _ := item["is_error"].(bool); failed {
					part.Level = "error"
				}
			default:
				part.Message = "unknown content " + kind + ": " + short(item)
			}
			out = append(out, part)
		}
		return out
	case "system":
		e.Message = "provider system " + stringField(value, "subtype") + ": " + short(value["message"])
	default:
		e.Message = "provider event " + typ + ": " + short(value)
	}
	if e.Message == "" {
		e.Message = "provider event " + typ + ": " + short(value)
	}
	return []Event{e}
}
