package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AbrahamCete/embalses-cli/internal/embalses"
)

type failingOut struct{}

func (failingOut) Write([]byte) (int, error) {
	return 0, errors.New("broken pipe")
}

func newMCPTestServer(t *testing.T, slowCh <-chan struct{}) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slowCh != nil {
			select {
			case <-slowCh:
			case <-r.Context().Done():
				return
			}
		}
		switch r.URL.Path {
		case "/Embalses_Mapa/FeatureServer/0/query":
			_, _ = w.Write([]byte(`{
				"features": [
					{
						"attributes": {
							"EMBALSE_ID": 93, "embalse_nombre": "Celemín",
							"ambito_id": 15, "ambito_nombre": "Guadalete-Barbate",
							"agua_actual": 33, "agua_total": 45,
							"Porcentaje_Reserva": 73.33, "Variacion_Reserva": 2, "Variacion_Porcentaje": 4.44,
							"Uso": "Consuntivo", "electrico_flag": 0, "energia_actual": null, "energia_total": 0,
							"fecha": 1797292800000, "boletin_anyo": 2026, "boletin_num": 50
						}
					},
					{
						"attributes": {
							"EMBALSE_ID": 237, "embalse_nombre": "Portodemouros",
							"ambito_id": 14, "ambito_nombre": "Galicia Costa",
							"agua_actual": 87, "agua_total": 297,
							"Porcentaje_Reserva": 29.29, "Variacion_Reserva": -9, "Variacion_Porcentaje": -3.03,
							"Uso": "Hidroeléctrico", "electrico_flag": 1, "energia_actual": 4, "energia_total": 39, "Porcentaje_Energia": 10.26,
							"fecha": 1797292800000, "boletin_anyo": 2026, "boletin_num": 50
						}
					}
				]
			}`))
		case "/Embalses_Total/FeatureServer/0/query":
			_, _ = w.Write([]byte(`{
				"features": [
					{"attributes": {"EMBALSE_ID": 93, "embalse_nombre": "Celemín", "ambito_id": 15, "ambito_nombre": "Guadalete-Barbate", "agua_actual": 33, "agua_total": 45, "Porcentaje_Reserva": 73.33, "Variacion_Reserva": 2, "fecha": 1797292800000, "boletin_anyo": 2026, "boletin_num": 50}},
					{"attributes": {"EMBALSE_ID": 93, "embalse_nombre": "Celemín", "ambito_id": 15, "ambito_nombre": "Guadalete-Barbate", "agua_actual": 25, "agua_total": 45, "Porcentaje_Reserva": 55.56, "Variacion_Reserva": 1, "fecha": 1765843200000, "boletin_anyo": 2025, "boletin_num": 50}}
				]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

const validInitFrame = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test-client","version":"1.0"}}}`

func TestMCPProtocolAndTools(t *testing.T) {
	srv := newMCPTestServer(t, nil)
	client := embalses.NewClient(embalses.WithBaseURL(srv.URL), embalses.WithHTTPClient(srv.Client()), embalses.WithRetryDelay(0))

	input := strings.Join([]string{
		`{bad json`,
		`1e9999`,
		"{\"jsonrpc\":\"2.0\",\"id\":\"\xff\",\"method\":\"ping\"}",
		`{"jsonrpc":"2.0","id":99,"method":"tools/list"}`,
		validInitFrame,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"embalses_summary","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"embalses_list_basins","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"embalses_list_reservoirs","arguments":{"use":"consuntivo","sort":"percent-asc","limit":5}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"embalses_show_reservoir","arguments":{"reservoir":"celemin"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"embalses_reservoir_history","arguments":{"reservoir":"93","weeks":10}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"embalses_compare_years","arguments":{"reservoir":"93","years":10}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"embalses_show_reservoir","arguments":{"RESERVOIR":"93"}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"embalses_show_reservoir","arguments":{"reservoir":"93","reservoir":"237"}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"embalses_show_reservoir","arguments":{"reservoir":"nonexistent"}}}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	if err := ServeStdio(context.Background(), client, "0.1.0-test", strings.NewReader(input), &out); err != nil {
		t.Fatalf("ServeStdio failed: %v", err)
	}
	if bytes.Contains(out.Bytes(), []byte{0xff}) {
		t.Fatalf("invalid UTF-8 escaped onto stdout")
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 15 {
		t.Fatalf("expected 15 responses, got %d:\n%s", len(lines), out.String())
	}

	byID := map[string]map[string]any{}
	for _, line := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid JSON response %q: %v", line, err)
		}
		if m["id"] != nil {
			rawID, _ := json.Marshal(m["id"])
			byID[string(rawID)] = m
		}
	}

	if int(byID["99"]["error"].(map[string]any)["code"].(float64)) != -32600 {
		t.Fatalf("pre-init tools/list must return -32600, got %+v", byID["99"])
	}
	tools := byID["2"]["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 6 {
		t.Fatalf("expected 6 tools, got %d", len(tools))
	}
	for _, id := range []string{"3", "4", "5", "6", "7", "8"} {
		res := byID[id]["result"].(map[string]any)
		if isErr, _ := res["isError"].(bool); isErr {
			t.Fatalf("tool id=%s returned unexpected isError: %+v", id, res)
		}
	}
	for _, id := range []string{"9", "10"} {
		if int(byID[id]["error"].(map[string]any)["code"].(float64)) != -32602 {
			t.Fatalf("id=%s expected -32602, got %+v", id, byID[id])
		}
	}
	if nf := byID["11"]["result"].(map[string]any); nf["isError"] != true {
		t.Fatalf("not found tool call expected isError=true, got %+v", nf)
	}
}

func TestMCPLifecycleCancelIdleAndOversize(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	srv := newMCPTestServer(t, release)
	client := embalses.NewClient(embalses.WithBaseURL(srv.URL), embalses.WithHTTPClient(srv.Client()), embalses.WithRetryDelay(0))

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- ServeStdio(ctx, client, "0.1.0-test", inR, outW)
		_ = outW.Close()
	}()

	dec := json.NewDecoder(outR)
	_, _ = inW.Write([]byte(validInitFrame + "\n"))
	var initResp map[string]any
	if err := dec.Decode(&initResp); err != nil {
		t.Fatalf("init decode failed: %v", err)
	}

	_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","id":"a","method":"tools/call","params":{"name":"embalses_summary","arguments":{}}}` + "\n"))
	_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"\u0061"}}` + "\n"))
	_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","id":200,"method":"ping"}` + "\n"))

	var pingResp map[string]any
	if err := dec.Decode(&pingResp); err != nil || int(pingResp["id"].(float64)) != 200 {
		t.Fatalf("ping failed: %v %+v", err, pingResp)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeStdio failed on cancel: %v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("ServeStdio hung on idle pipe after cancel")
	}
	_ = inW.Close()

	// Oversized line continues cleanly.
	var buf bytes.Buffer
	buf.WriteString(strings.Repeat("x", maxFrameBytes+32))
	buf.WriteByte('\n')
	buf.WriteString(`{"jsonrpc":"2.0","id":77,"method":"ping"}` + "\n")
	var out bytes.Buffer
	if err := ServeStdio(context.Background(), client, "0.1.0-test", &buf, &out); err != nil {
		t.Fatalf("oversize ServeStdio failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "-32600") || !strings.Contains(lines[1], `"id":77`) {
		t.Fatalf("unexpected oversize output:\n%s", out.String())
	}

	// Write failure propagates error.
	if err := ServeStdio(context.Background(), client, "0.1.0-test", strings.NewReader(validInitFrame+"\n"), failingOut{}); err == nil {
		t.Fatal("expected error on stdout write failure")
	}
}
