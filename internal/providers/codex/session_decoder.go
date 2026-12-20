package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

type sessionEvent struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type eventPayload struct {
	Type       string      `json:"type"`
	Info       *tokenInfo  `json:"info,omitempty"`
	RateLimits *rateLimits `json:"rate_limits,omitempty"`
}

type tokenInfo struct {
	TotalTokenUsage    tokenUsage `json:"total_token_usage"`
	LastTokenUsage     tokenUsage `json:"last_token_usage"`
	ModelContextWindow int        `json:"model_context_window"`
}

type tokenUsage struct {
	InputTokens           int `json:"input_tokens"`
	CachedInputTokens     int `json:"cached_input_tokens"`
	OutputTokens          int `json:"output_tokens"`
	ReasoningOutputTokens int `json:"reasoning_output_tokens"`
	TotalTokens           int `json:"total_tokens"`
}

type sessionLine struct {
	Timestamp    string
	LineNumber   int
	EventPayload *eventPayload
}

// walkSessionFileFrom walks complete JSONL records starting at byteOffset.
func walkSessionFileFrom(path string, byteOffset int64, startLine int, fn func(sessionLine) error) (int64, int, error) {
	return walkSessionFileRange(path, byteOffset, -1, startLine, fn)
}

// walkSessionFileRange is the bounded form used when a caller must parse a
// filesystem snapshot without consuming bytes appended after it was taken.
// A negative endOffset reads through the current EOF.
func walkSessionFileRange(path string, byteOffset int64, endOffset int64, startLine int, fn func(sessionLine) error) (int64, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return byteOffset, startLine, err
	}
	defer f.Close()

	if _, err := f.Seek(byteOffset, io.SeekStart); err != nil {
		return byteOffset, startLine, err
	}

	var source io.Reader = f
	if endOffset >= 0 {
		if endOffset < byteOffset {
			return byteOffset, startLine, fmt.Errorf("codex session end offset %d precedes start offset %d", endOffset, byteOffset)
		}
		source = io.LimitReader(f, endOffset-byteOffset)
	}
	reader := bufio.NewReaderSize(source, 512*1024)
	nextOffset := byteOffset
	lineNumber := startLine
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > maxScannerBufferSize {
			nextOffset += int64(len(line))
			lineNumber++
			if readErr == io.EOF {
				return nextOffset, lineNumber, nil
			}
			if readErr != nil {
				return nextOffset, lineNumber, readErr
			}
			continue
		}
		if len(line) == 0 && readErr == io.EOF {
			return nextOffset, lineNumber, nil
		}

		// Do not consume a partially-written final record.
		if readErr == io.EOF && !json.Valid(bytes.TrimSpace(line)) {
			return nextOffset, lineNumber, nil
		}

		lineNumber++
		nextOffset += int64(len(line))
		if record, ok := decodeSessionLine(line, lineNumber); ok {
			if err := fn(record); err != nil {
				return nextOffset, lineNumber, err
			}
		}

		if readErr == io.EOF {
			return nextOffset, lineNumber, nil
		}
		if readErr != nil {
			return nextOffset, lineNumber, readErr
		}
	}
}

func decodeSessionLine(line []byte, lineNumber int) (sessionLine, bool) {
	if !bytes.Contains(line, []byte(`"type":"event_msg"`)) {
		return sessionLine{}, false
	}

	var event sessionEvent
	if err := json.Unmarshal(line, &event); err != nil {
		return sessionLine{}, false
	}
	if event.Type != "event_msg" {
		return sessionLine{}, false
	}

	var payload eventPayload
	if json.Unmarshal(event.Payload, &payload) != nil {
		return sessionLine{}, false
	}
	return sessionLine{
		Timestamp:    event.Timestamp,
		LineNumber:   lineNumber,
		EventPayload: &payload,
	}, true
}
