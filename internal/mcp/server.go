package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/AbrahamCete/embalses-cli/internal/embalses"
)

const (
	defaultProtocolVersion = "2025-06-18"
	maxFrameBytes          = 10 << 20 // 10 MiB per JSON-RPC line
	maxConcurrentToolCalls = 4
	maxInflightToolCalls   = 16
	defaultToolTimeout     = 25 * time.Second
	eofDrainTimeout        = 5 * time.Second
)

var supportedProtocolVersions = map[string]bool{
	"2024-11-05": true,
	"2025-06-18": true,
}

var mcpAllowedUses = map[string]bool{
	"consuntivo":     true,
	"hidroelectrico": true,
}

var mcpAllowedSorts = map[string]bool{
	"percent-asc":   true,
	"percent-desc":  true,
	"water-desc":    true,
	"capacity-desc": true,
	"delta-asc":     true,
	"delta-desc":    true,
	"name":          true,
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
}

type toolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
	Annotations toolAnnotations `json:"annotations"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type readEvent struct {
	line     []byte
	tooLarge bool
	err      error
}

type inflightEntry struct {
	token  uint64
	cancel context.CancelFunc
}

// ServeStdio runs a strictly read-only MCP JSON-RPC 2.0 server over stdin/stdout.
func ServeStdio(ctx context.Context, client *embalses.Client, version string, stdin io.Reader, stdout io.Writer) error {
	if client == nil {
		client = embalses.NewClient()
	}
	if version == "" {
		version = "dev"
	}

	sessionCtx, sessionCancel := context.WithCancel(ctx)
	defer sessionCancel()

	var writeMu sync.Mutex
	var fatalWriteErr error
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	send := func(resp rpcResponse) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if fatalWriteErr != nil {
			return fatalWriteErr
		}
		if err := enc.Encode(resp); err != nil {
			fatalWriteErr = err
			sessionCancel()
			return err
		}
		return nil
	}
	getWriteErr := func() error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return fatalWriteErr
	}

	events := make(chan readEvent, 1)
	go readFrames(sessionCtx, stdin, events)

	var inflightMu sync.Mutex
	inflight := map[string]inflightEntry{}
	var tokenSeq atomic.Uint64
	sem := make(chan struct{}, maxConcurrentToolCalls)
	var wg sync.WaitGroup
	initialized := false

	waitWorkers := func(drain time.Duration) {
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		if drain <= 0 {
			sessionCancel()
			<-done
			return
		}
		timer := time.NewTimer(drain)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			sessionCancel()
			<-done
		}
	}

	for {
		var ev readEvent
		var ok bool
		select {
		case <-sessionCtx.Done():
			waitWorkers(0)
			return getWriteErr()
		case ev, ok = <-events:
			if !ok {
				waitWorkers(eofDrainTimeout)
				return getWriteErr()
			}
		}

		if ev.err != nil {
			waitWorkers(0)
			if werr := getWriteErr(); werr != nil {
				return werr
			}
			return ev.err
		}
		if ev.tooLarge {
			if err := send(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32600, Message: fmt.Sprintf("invalid request: frame exceeds %d-byte limit", maxFrameBytes)},
			}); err != nil {
				waitWorkers(0)
				return err
			}
			continue
		}

		trimmed := bytes.TrimSpace(ev.line)
		if len(trimmed) == 0 {
			continue
		}
		if !utf8.Valid(trimmed) {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error: invalid UTF-8"}}); err != nil {
				waitWorkers(0)
				return err
			}
			continue
		}
		if !json.Valid(trimmed) {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error: malformed JSON"}}); err != nil {
				waitWorkers(0)
				return err
			}
			continue
		}
		if trimmed[0] != '{' {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: expected JSON object"}}); err != nil {
				waitWorkers(0)
				return err
			}
			continue
		}

		raw, err := parseObjectNoDuplicateKeys(trimmed)
		if err != nil {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: " + err.Error()}}); err != nil {
				waitWorkers(0)
				return err
			}
			continue
		}

		var jrpc string
		if rawJrpc, ok := raw["jsonrpc"]; !ok || json.Unmarshal(rawJrpc, &jrpc) != nil || jrpc != "2.0" {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: jsonrpc must be \"2.0\""}}); err != nil {
				waitWorkers(0)
				return err
			}
			continue
		}
		var method string
		if rawMethod, ok := raw["method"]; !ok || json.Unmarshal(rawMethod, &method) != nil || strings.TrimSpace(method) == "" {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: method must be a non-empty string"}}); err != nil {
				waitWorkers(0)
				return err
			}
			continue
		}

		idRaw, hasID := raw["id"]
		if !hasID {
			if method == "notifications/cancelled" {
				if p, ok := raw["params"]; ok {
					var cparams struct {
						RequestID json.RawMessage `json:"requestId"`
					}
					if json.Unmarshal(p, &cparams) == nil && len(cparams.RequestID) > 0 {
						if key, ok := canonicalRequestID(cparams.RequestID); ok {
							inflightMu.Lock()
							if entry, exists := inflight[key]; exists {
								entry.cancel()
							}
							inflightMu.Unlock()
						}
					}
				}
			}
			continue
		}

		idKey, validID := canonicalRequestID(idRaw)
		if !validID {
			if err := send(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: id must be a string or integer"}}); err != nil {
				waitWorkers(0)
				return err
			}
			continue
		}

		params, hasParams := raw["params"]
		switch method {
		case "initialize":
			if initialized {
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server already initialized"}}); err != nil {
					waitWorkers(0)
					return err
				}
				continue
			}
			resp, okInit := handleInitialize(idRaw, version, params, hasParams)
			if okInit {
				initialized = true
			}
			if err := send(resp); err != nil {
				waitWorkers(0)
				return err
			}

		case "ping":
			if hasParams {
				if err := validateEmptyObjectParams(params); err != nil {
					if serr := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid ping params: " + err.Error()}}); serr != nil {
						waitWorkers(0)
						return serr
					}
					continue
				}
			}
			if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Result: map[string]any{}}); err != nil {
				waitWorkers(0)
				return err
			}

		case "tools/list":
			if !initialized {
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server not initialized"}}); err != nil {
					waitWorkers(0)
					return err
				}
				continue
			}
			if hasParams {
				if err := validateToolsListParams(params); err != nil {
					if serr := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid tools/list params: " + err.Error()}}); serr != nil {
						waitWorkers(0)
						return serr
					}
					continue
				}
			}
			if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Result: map[string]any{"tools": listTools()}}); err != nil {
				waitWorkers(0)
				return err
			}

		case "tools/call":
			if !initialized {
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server not initialized"}}); err != nil {
					waitWorkers(0)
					return err
				}
				continue
			}
			if !hasParams {
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: missing params"}}); err != nil {
					waitWorkers(0)
					return err
				}
				continue
			}

			reqCtx, cancel := context.WithTimeout(sessionCtx, defaultToolTimeout)
			tok := tokenSeq.Add(1)

			inflightMu.Lock()
			if _, dup := inflight[idKey]; dup {
				inflightMu.Unlock()
				cancel()
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: duplicate in-flight request id"}}); err != nil {
					waitWorkers(0)
					return err
				}
				continue
			}
			if len(inflight) >= maxInflightToolCalls {
				inflightMu.Unlock()
				cancel()
				if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32000, Message: "server busy: too many concurrent tool calls"}}); err != nil {
					waitWorkers(0)
					return err
				}
				continue
			}
			inflight[idKey] = inflightEntry{token: tok, cancel: cancel}
			inflightMu.Unlock()

			idCopy := append(json.RawMessage(nil), idRaw...)
			paramsCopy := append(json.RawMessage(nil), params...)

			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() {
					cancel()
					inflightMu.Lock()
					if cur, exists := inflight[idKey]; exists && cur.token == tok {
						delete(inflight, idKey)
					}
					inflightMu.Unlock()
				}()

				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-reqCtx.Done():
					return
				}

				resp := handleToolCall(reqCtx, client, idCopy, paramsCopy)
				if reqCtx.Err() != nil {
					return
				}
				_ = send(resp)
			}()

		default:
			if err := send(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", method)}}); err != nil {
				waitWorkers(0)
				return err
			}
		}
	}
}

func readFrames(ctx context.Context, r io.Reader, out chan<- readEvent) {
	defer close(out)
	br := bufio.NewReaderSize(r, 64*1024)
	var buf bytes.Buffer

	for {
		buf.Reset()
		tooLarge := false
		for {
			chunk, err := br.ReadSlice('\n')
			if errors.Is(err, bufio.ErrBufferFull) {
				if !tooLarge {
					if buf.Len()+len(chunk) > maxFrameBytes {
						tooLarge = true
						buf.Reset()
					} else {
						buf.Write(chunk)
					}
				}
				continue
			}
			if !tooLarge {
				if buf.Len()+len(chunk) > maxFrameBytes {
					tooLarge = true
					buf.Reset()
				} else {
					buf.Write(chunk)
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					if tooLarge {
						select {
						case out <- readEvent{tooLarge: true}:
						case <-ctx.Done():
						}
					} else if buf.Len() > 0 {
						line := append([]byte(nil), buf.Bytes()...)
						select {
						case out <- readEvent{line: line}:
						case <-ctx.Done():
						}
					}
					return
				}
				select {
				case out <- readEvent{err: err}:
				case <-ctx.Done():
				}
				return
			}
			ev := readEvent{tooLarge: tooLarge}
			if !tooLarge {
				ev.line = append([]byte(nil), buf.Bytes()...)
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
			break
		}
	}
}

func canonicalRequestID(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return "", false
		}
		return "s:" + s, true
	}
	if (trimmed[0] >= '0' && trimmed[0] <= '9') || trimmed[0] == '-' {
		if bytes.ContainsAny(trimmed, ".eE") {
			return "", false
		}
		n, err := strconv.ParseInt(string(trimmed), 10, 64)
		if err != nil {
			return "", false
		}
		return "n:" + strconv.FormatInt(n, 10), true
	}
	return "", false
}

func parseObjectNoDuplicateKeys(raw []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("expected JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, errors.New("expected string key")
		}
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("duplicate key %q", key)
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		fields[key] = val
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, errors.New("unterminated JSON object")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("unexpected trailing tokens")
	}
	return fields, nil
}

func validateEmptyObjectParams(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("params must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	for k := range fields {
		if k != "_meta" {
			return fmt.Errorf("unexpected parameter %q", k)
		}
	}
	return nil
}

func validateToolsListParams(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("params must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return err
	}
	for k, v := range fields {
		switch k {
		case "_meta":
		case "cursor":
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				return errors.New("cursor must be a string")
			}
		default:
			return fmt.Errorf("unexpected parameter %q", k)
		}
	}
	return nil
}

func handleInitialize(id json.RawMessage, version string, rawParams json.RawMessage, hasParams bool) (rpcResponse, bool) {
	if !hasParams {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: params object is required"}}, false
	}
	trimmed := bytes.TrimSpace(rawParams)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: expected JSON object"}}, false
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: " + err.Error()}}, false
	}

	rawProto, okProto := fields["protocolVersion"]
	var protoReq string
	if !okProto || json.Unmarshal(rawProto, &protoReq) != nil || strings.TrimSpace(protoReq) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: protocolVersion must be a non-empty string"}}, false
	}
	rawCaps, okCaps := fields["capabilities"]
	if !okCaps || len(bytes.TrimSpace(rawCaps)) == 0 || bytes.TrimSpace(rawCaps)[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: capabilities must be a JSON object"}}, false
	}
	rawClient, okClient := fields["clientInfo"]
	if !okClient || len(bytes.TrimSpace(rawClient)) == 0 || bytes.TrimSpace(rawClient)[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo must be a JSON object"}}, false
	}
	clientFields, err := parseObjectNoDuplicateKeys(bytes.TrimSpace(rawClient))
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo: " + err.Error()}}, false
	}
	var clientName string
	if rn, ok := clientFields["name"]; !ok || json.Unmarshal(rn, &clientName) != nil || strings.TrimSpace(clientName) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid initialize params: clientInfo.name must be a non-empty string"}}, false
	}

	proto := defaultProtocolVersion
	if supportedProtocolVersions[protoReq] {
		proto = protoReq
	}
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"protocolVersion": proto,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "embalses-cli", "version": version},
		},
	}, true
}

func listTools() []toolDefinition {
	ro := toolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: false,
		IdempotentHint:  true,
		OpenWorldHint:   true,
	}
	return []toolDefinition{
		{
			Name:        "embalses_summary",
			Description: "Return Spain's current national water reserve summary (or one river basin's summary) from MITECO's Boletín Hidrológico Nacional (hm³, capacity, %, weekly delta, and breakdown by use).",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"basin": map[string]any{"type": "string", "description": "Optional Spanish river basin name or numeric ámbito ID."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "embalses_list_basins",
			Description: "List Spain's 16 river basins (ámbitos) with aggregated current water reserves (hm³), capacity, reserve percentage, and weekly variation.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"search": map[string]any{"type": "string", "description": "Optional accent-insensitive river basin name filter."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "embalses_list_reservoirs",
			Description: "Filter and rank Spain's 375 reservoirs from the latest weekly MITECO bulletin by river basin, use (consuntivo/hidroelectrico), name, and sort order.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"basin":  map[string]any{"type": "string", "description": "Optional river basin name or numeric ámbito ID."},
					"use":    map[string]any{"type": "string", "enum": []string{"consuntivo", "hidroelectrico"}, "description": "Optional reservoir use filter."},
					"search": map[string]any{"type": "string", "description": "Optional accent-insensitive reservoir or basin filter."},
					"sort":   map[string]any{"type": "string", "enum": embalses.ValidSortOrders, "description": "Sort mode (default percent-asc)."},
					"limit":  map[string]any{"type": "integer", "minimum": 0, "maximum": 500, "description": "Maximum reservoirs to return (default 25, 0 for all)."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "embalses_show_reservoir",
			Description: "Return the latest MITECO bulletin snapshot for one Spanish reservoir (by accent-insensitive name or numeric EMBALSE_ID), including coordinates and hydroelectric GWh when applicable.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"reservoir"},
				"properties": map[string]any{
					"reservoir": map[string]any{"type": "string", "minLength": 1, "pattern": `\S`, "description": "Reservoir name or numeric EMBALSE_ID."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "embalses_reservoir_history",
			Description: "Fetch a reservoir's deduplicated weekly historical reserve series from MITECO (1988-present, UTC dates, sorted chronologically).",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"reservoir"},
				"properties": map[string]any{
					"reservoir": map[string]any{"type": "string", "minLength": 1, "pattern": `\S`, "description": "Reservoir name or numeric EMBALSE_ID."},
					"weeks":     map[string]any{"type": "integer", "minimum": 0, "maximum": 2500, "description": "Maximum number of latest weekly bulletins (default 52, 0 for all in range)."},
					"from":      map[string]any{"type": "string", "pattern": `^\d{4}-\d{2}-\d{2}$`, "description": "Optional inclusive start date YYYY-MM-DD."},
					"to":        map[string]any{"type": "string", "pattern": `^\d{4}-\d{2}-\d{2}$`, "description": "Optional inclusive end date YYYY-MM-DD."},
				},
			},
			Annotations: ro,
		},
		{
			Name:        "embalses_compare_years",
			Description: "Compare a reservoir's current bulletin week against the same week of the previous N years (default 10), returning 1-year delta, N-year mean hm³ & %, and drought anomaly.",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []string{"reservoir"},
				"properties": map[string]any{
					"reservoir": map[string]any{"type": "string", "minLength": 1, "pattern": `\S`, "description": "Reservoir name or numeric EMBALSE_ID."},
					"years":     map[string]any{"type": "integer", "minimum": 1, "maximum": 35, "description": "Number of prior years to compare against (default 10)."},
				},
			},
			Annotations: ro,
		},
	}
}

func parseStrictArgs(raw json.RawMessage, allowed map[string]bool) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	if trimmed[0] != '{' {
		return nil, errors.New("arguments must be a JSON object")
	}
	fields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return nil, err
	}
	for k, v := range fields {
		if !allowed[k] {
			return nil, fmt.Errorf("unknown argument %q", k)
		}
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return nil, fmt.Errorf("argument %q must not be null", k)
		}
	}
	return fields, nil
}

func decodeString(raw json.RawMessage, name string) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fmt.Errorf("argument %q must be a string", name)
	}
	return s, nil
}

func decodeIntegral(raw json.RawMessage, name string, minVal, maxVal int) (int, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] == '"' || trimmed[0] == '{' || trimmed[0] == '[' || trimmed[0] == 't' || trimmed[0] == 'f' {
		return 0, fmt.Errorf("argument %q must be an integer", name)
	}
	if !bytes.ContainsAny(trimmed, ".eE") {
		n, err := strconv.ParseInt(string(trimmed), 10, 64)
		if err != nil || n < int64(minVal) || n > int64(maxVal) {
			return 0, fmt.Errorf("argument %q must be an integer between %d and %d", name, minVal, maxVal)
		}
		return int(n), nil
	}
	var f float64
	if err := json.Unmarshal(trimmed, &f); err != nil || math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
		return 0, fmt.Errorf("argument %q must be an integer", name)
	}
	if f < float64(minVal) || f > float64(maxVal) {
		return 0, fmt.Errorf("argument %q must be an integer between %d and %d", name, minVal, maxVal)
	}
	return int(f), nil
}

func decodeRequiredReservoir(fields map[string]json.RawMessage) (string, error) {
	raw, ok := fields["reservoir"]
	if !ok {
		return "", errors.New("reservoir is required")
	}
	s, err := decodeString(raw, "reservoir")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(s) == "" {
		return "", errors.New("reservoir must not be blank")
	}
	return s, nil
}

func invalidParamsError(id json.RawMessage, msg string) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid arguments: " + msg}}
}

func toolJSONResponse(id json.RawMessage, payload any, isError bool) rpcResponse {
	b, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32603, Message: "failed to encode tool response"}}
	}
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: toolCallResult{
			Content: []toolContent{{Type: "text", Text: string(b)}},
			IsError: isError,
		},
	}
}

func mapDomainError(id json.RawMessage, err error) rpcResponse {
	var valErr *embalses.ValidationError
	if errors.As(err, &valErr) {
		return invalidParamsError(id, valErr.Message)
	}
	var ambErr *embalses.AmbiguousMatchError
	if errors.As(err, &ambErr) {
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":          "ambiguous_" + ambErr.Kind,
				"message":       ambErr.Error(),
				"total_matches": ambErr.TotalMatches,
				"candidates":    ambErr.Candidates,
			},
		}, true)
	}
	var nfErr *embalses.NotFoundError
	if errors.As(err, &nfErr) {
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":    "not_found",
				"message": nfErr.Message,
			},
		}, true)
	}
	var upErr *embalses.UpstreamError
	if errors.As(err, &upErr) {
		code := "upstream_error"
		if upErr.Blocked {
			code = "rate_limited"
		}
		return toolJSONResponse(id, map[string]any{
			"error": map[string]any{
				"code":        code,
				"message":     upErr.Error(),
				"status_code": upErr.StatusCode,
				"retry_after": upErr.RetryAfter,
			},
		}, true)
	}
	return toolJSONResponse(id, map[string]any{
		"error": map[string]any{
			"code":    "internal_error",
			"message": err.Error(),
		},
	}, true)
}

func handleToolCall(ctx context.Context, client *embalses.Client, id json.RawMessage, rawParams json.RawMessage) rpcResponse {
	trimmed := bytes.TrimSpace(rawParams)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: expected JSON object"}}
	}
	topFields, err := parseObjectNoDuplicateKeys(trimmed)
	if err != nil {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: " + err.Error()}}
	}
	for k := range topFields {
		if k != "name" && k != "arguments" && k != "_meta" {
			return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: fmt.Sprintf("invalid tools/call params: unknown field %q", k)}}
		}
	}
	rawName, okName := topFields["name"]
	var toolName string
	if !okName || json.Unmarshal(rawName, &toolName) != nil || strings.TrimSpace(toolName) == "" {
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: name must be a non-empty string"}}
	}
	rawArgs := topFields["arguments"]

	switch toolName {
	case "embalses_summary":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"basin": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		var basin string
		if r, ok := fields["basin"]; ok {
			basin, err = decodeString(r, "basin")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		sum, err := client.Summary(ctx, basin)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, sum, false)

	case "embalses_list_basins":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"search": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		var search string
		if r, ok := fields["search"]; ok {
			search, err = decodeString(r, "search")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		basins, err := client.Basins(ctx, search)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, map[string]any{"count": len(basins), "basins": basins}, false)

	case "embalses_list_reservoirs":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"basin": true, "use": true, "search": true, "sort": true, "limit": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		opts := embalses.ListOptions{Sort: "percent-asc", Limit: 25}
		if r, ok := fields["basin"]; ok {
			opts.Basin, err = decodeString(r, "basin")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		if r, ok := fields["use"]; ok {
			u, err := decodeString(r, "use")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if !mcpAllowedUses[u] {
				return invalidParamsError(id, "use must be consuntivo or hidroelectrico")
			}
			opts.Use = u
		}
		if r, ok := fields["search"]; ok {
			opts.Search, err = decodeString(r, "search")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		if r, ok := fields["sort"]; ok {
			s, err := decodeString(r, "sort")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
			if !mcpAllowedSorts[s] {
				return invalidParamsError(id, fmt.Sprintf("sort must be one of %s", strings.Join(embalses.ValidSortOrders, ", ")))
			}
			opts.Sort = s
		}
		if r, ok := fields["limit"]; ok {
			opts.Limit, err = decodeIntegral(r, "limit", 0, 500)
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		rows, err := client.ListReservoirs(ctx, opts)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, map[string]any{"count": len(rows), "reservoirs": rows}, false)

	case "embalses_show_reservoir":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"reservoir": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		q, err := decodeRequiredReservoir(fields)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		res, err := client.ResolveReservoir(ctx, q)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, res, false)

	case "embalses_reservoir_history":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"reservoir": true, "weeks": true, "from": true, "to": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		q, err := decodeRequiredReservoir(fields)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		opts := embalses.HistoryOptions{Weeks: 52}
		if r, ok := fields["weeks"]; ok {
			opts.Weeks, err = decodeIntegral(r, "weeks", 0, 2500)
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		if r, ok := fields["from"]; ok {
			opts.From, err = decodeString(r, "from")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		if r, ok := fields["to"]; ok {
			opts.To, err = decodeString(r, "to")
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		res, err := client.ResolveReservoir(ctx, q)
		if err != nil {
			return mapDomainError(id, err)
		}
		hist, err := client.History(ctx, res, opts)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, hist, false)

	case "embalses_compare_years":
		fields, err := parseStrictArgs(rawArgs, map[string]bool{"reservoir": true, "years": true})
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		q, err := decodeRequiredReservoir(fields)
		if err != nil {
			return invalidParamsError(id, err.Error())
		}
		years := 10
		if r, ok := fields["years"]; ok {
			years, err = decodeIntegral(r, "years", 1, 35)
			if err != nil {
				return invalidParamsError(id, err.Error())
			}
		}
		res, err := client.ResolveReservoir(ctx, q)
		if err != nil {
			return mapDomainError(id, err)
		}
		cmp, err := client.CompareYears(ctx, res, years)
		if err != nil {
			return mapDomainError(id, err)
		}
		return toolJSONResponse(id, cmp, false)

	default:
		return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", toolName)}}
	}
}
