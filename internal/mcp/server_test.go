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
	"sync/atomic"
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
		case "/Embalses_Total/FeatureServer/0":
			_, _ = w.Write([]byte(`{"objectIdField":"OBJECTID"}`))
		case "/Embalses_Total/FeatureServer/0/query":
			where := r.URL.Query().Get("where")
			if strings.Contains(where, "EMBALSE_ID=83") {
				_, _ = w.Write([]byte(`{
					"features": [
						{"attributes": {"OBJECTID": 10, "EMBALSE_ID": 83, "embalse_nombre": "Castilseras", "ambito_id": 4, "ambito_nombre": "Guadiana", "agua_actual": 5, "agua_total": 5, "Porcentaje_Reserva": 100, "Variacion_Reserva": 0, "fecha": 1481587200000, "boletin_anyo": 2016, "boletin_num": 50}}
					]
				}`))
				return
			}
			if strings.Contains(where, "boletin_anyo<2026") {
				_, _ = w.Write([]byte(`{
					"features": [
						{"attributes": {"OBJECTID": 2, "EMBALSE_ID": 93, "embalse_nombre": "Celemín", "ambito_id": 15, "ambito_nombre": "Guadalete-Barbate", "agua_actual": 25, "agua_total": 45, "Porcentaje_Reserva": 55.56, "Variacion_Reserva": 1, "fecha": 1765843200000, "boletin_anyo": 2025, "boletin_num": 50}}
					]
				}`))
				return
			}
			_, _ = w.Write([]byte(`{
				"features": [
					{"attributes": {"OBJECTID": 1, "EMBALSE_ID": 93, "embalse_nombre": "Celemín", "ambito_id": 15, "ambito_nombre": "Guadalete-Barbate", "agua_actual": 33, "agua_total": 45, "Porcentaje_Reserva": 73.33, "Variacion_Reserva": 2, "fecha": 1797292800000, "boletin_anyo": 2026, "boletin_num": 50}},
					{"attributes": {"OBJECTID": 2, "EMBALSE_ID": 93, "embalse_nombre": "Celemín", "ambito_id": 15, "ambito_nombre": "Guadalete-Barbate", "agua_actual": 25, "agua_total": 45, "Porcentaje_Reserva": 55.56, "Variacion_Reserva": 1, "fecha": 1765843200000, "boletin_anyo": 2025, "boletin_num": 50}}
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

func TestMCPAuditRegressions(t *testing.T) {
	t.Run("H04 running and queued deadlines return timeout tool errors instead of dropping", func(t *testing.T) {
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
			done <- serveStdio(ctx, client, "0.1.0-test", inR, outW, serveOptions{
				toolTimeout:          90 * time.Millisecond,
				eofDrainTimeout:      time.Second,
				writeShutdownTimeout: 100 * time.Millisecond,
			})
			_ = outW.Close()
		}()

		dec := json.NewDecoder(outR)
		_, _ = inW.Write([]byte(validInitFrame + "\n"))
		var initResp map[string]any
		if err := dec.Decode(&initResp); err != nil {
			t.Fatalf("init decode failed: %v", err)
		}

		// Submit 5 concurrent calls (> maxConcurrentToolCalls=4) so 4 run and 1 waits in queue.
		for _, id := range []string{`"t1"`, `"t2"`, `"t3"`, `"t4"`, `"t5"`} {
			_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","id":` + id + `,"method":"tools/call","params":{"name":"embalses_summary","arguments":{}}}` + "\n"))
		}

		got := map[string]bool{}
		for range 5 {
			var resp map[string]any
			if err := dec.Decode(&resp); err != nil {
				t.Fatalf("expected timeout response for all 5 calls, got decode err after %v: %v", got, err)
			}
			idStr, _ := resp["id"].(string)
			res, ok := resp["result"].(map[string]any)
			if !ok || res["isError"] != true {
				t.Fatalf("expected isError=true timeout tool result for %q, got %+v", idStr, resp)
			}
			content := res["content"].([]any)[0].(map[string]any)["text"].(string)
			if !strings.Contains(content, `"timeout"`) {
				t.Fatalf("expected timeout error code for %q, got %s", idStr, content)
			}
			got[idStr] = true
		}
		if len(got) != 5 {
			t.Fatalf("expected 5 distinct timeout replies, got %v", got)
		}

		_ = inW.Close()
		if err := <-done; err != nil {
			t.Fatalf("serveStdio failed: %v", err)
		}
	})

	t.Run("M05 historical-only ID and M06 pre-IO date validation", func(t *testing.T) {
		var hits atomic.Int64
		baseSrv := newMCPTestServer(t, nil)
		countingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			req, _ := http.NewRequestWithContext(r.Context(), r.Method, baseSrv.URL+r.URL.RequestURI(), nil)
			resp, err := baseSrv.Client().Do(req)
			if err != nil {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			defer resp.Body.Close()
			w.WriteHeader(resp.StatusCode)
			_, _ = io.Copy(w, resp.Body)
		}))
		t.Cleanup(countingSrv.Close)

		client := embalses.NewClient(embalses.WithBaseURL(countingSrv.URL), embalses.WithHTTPClient(countingSrv.Client()), embalses.WithRetryDelay(0))

		invalidInput := strings.Join([]string{
			validInitFrame,
			`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"embalses_reservoir_history","arguments":{"reservoir":"93","from":""}}}`,
			`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"embalses_reservoir_history","arguments":{"reservoir":"93","to":""}}}`,
			`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"embalses_reservoir_history","arguments":{"reservoir":"93","from":"2026-02-30"}}}`,
			`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"embalses_reservoir_history","arguments":{"reservoir":"93","from":"2026-12-15","to":"2026-01-01"}}}`,
		}, "\n") + "\n"
		var out bytes.Buffer
		if err := ServeStdio(context.Background(), client, "0.1.0-test", strings.NewReader(invalidInput), &out); err != nil {
			t.Fatalf("ServeStdio failed: %v", err)
		}
		if hits.Load() != 0 {
			t.Fatalf("expected 0 HTTP requests for invalid MCP history dates, got %d", hits.Load())
		}
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n")[1:] {
			var m map[string]any
			_ = json.Unmarshal([]byte(line), &m)
			if int(m["error"].(map[string]any)["code"].(float64)) != -32602 {
				t.Fatalf("expected -32602 for invalid date, got %+v", m)
			}
		}

		// M05: historical-only numeric ID 83 succeeds.
		out.Reset()
		histInput := strings.Join([]string{
			validInitFrame,
			`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"embalses_reservoir_history","arguments":{"reservoir":"83","from":"2016-12-13","to":"2016-12-13"}}}`,
		}, "\n") + "\n"
		if err := ServeStdio(context.Background(), client, "0.1.0-test", strings.NewReader(histInput), &out); err != nil {
			t.Fatalf("ServeStdio M05 failed: %v", err)
		}
		if !strings.Contains(out.String(), "Castilseras") {
			t.Fatalf("expected Castilseras in M05 response, got %s", out.String())
		}
	})

	t.Run("M07 malformed cancellation ignored and L02 in-flight ID collision across methods", func(t *testing.T) {
		release := make(chan struct{})
		srv := newMCPTestServer(t, release)
		client := embalses.NewClient(embalses.WithBaseURL(srv.URL), embalses.WithHTTPClient(srv.Client()), embalses.WithRetryDelay(0))

		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		done := make(chan error, 1)
		go func() {
			done <- ServeStdio(context.Background(), client, "0.1.0-test", inR, outW)
			_ = outW.Close()
		}()

		dec := json.NewDecoder(outR)
		_, _ = inW.Write([]byte(validInitFrame + "\n"))
		var resp map[string]any
		if err := dec.Decode(&resp); err != nil {
			t.Fatalf("init failed: %v", err)
		}

		// Start slow call with id "a".
		_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","id":"a","method":"tools/call","params":{"name":"embalses_summary","arguments":{}}}` + "\n"))

		// L02: ping and tools/list colliding with in-flight id "a" must be rejected with -32600.
		_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","id":"a","method":"ping"}` + "\n"))
		_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","id":"a","method":"tools/list"}` + "\n"))
		for range 2 {
			resp = nil
			if err := dec.Decode(&resp); err != nil {
				t.Fatalf("collision decode failed: %v", err)
			}
			if int(resp["error"].(map[string]any)["code"].(float64)) != -32600 {
				t.Fatalf("expected -32600 on active ID collision, got %+v", resp)
			}
		}

		// M07: malformed cancellations must NOT cancel "a".
		_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"REQUESTID":"a"}}` + "\n"))
		_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"absent","requestId":"a"}}` + "\n"))
		_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"a","extra":true}}` + "\n"))
		_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"a","reason":123}}` + "\n"))
		_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"a","_meta":9}}` + "\n"))
		// Sync barrier ping with distinct id to ensure all notifications were processed.
		_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","id":201,"method":"ping"}` + "\n"))
		resp = nil
		if err := dec.Decode(&resp); err != nil || int(resp["id"].(float64)) != 201 {
			t.Fatalf("sync ping failed: %v %+v", err, resp)
		}

		// Now release HTTP and confirm "a" STILL completes with a valid result.
		close(release)
		resp = nil
		if err := dec.Decode(&resp); err != nil {
			t.Fatalf("expected original call 'a' to complete, got err: %v", err)
		}
		if resp["id"] != "a" || resp["result"] == nil {
			t.Fatalf("expected successful result for 'a', got %+v", resp)
		}

		_ = inW.Close()
		if err := <-done; err != nil {
			t.Fatalf("ServeStdio failed: %v", err)
		}
	})

	t.Run("M08 stalled stdout pipe still honors context cancellation promptly", func(t *testing.T) {
		srv := newMCPTestServer(t, nil)
		client := embalses.NewClient(embalses.WithBaseURL(srv.URL), embalses.WithHTTPClient(srv.Client()), embalses.WithRetryDelay(0))

		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		t.Cleanup(func() {
			_ = inW.Close()
			_ = outR.Close()
		})

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- serveStdio(ctx, client, "0.1.0-test", inR, outW, serveOptions{
				toolTimeout:          time.Second,
				eofDrainTimeout:      time.Second,
				writeShutdownTimeout: 80 * time.Millisecond,
			})
		}()

		// Write init + huge ping ID without reading from outR so stdout.Write blocks.
		bigID := strings.Repeat("x", 262144)
		_, _ = inW.Write([]byte(validInitFrame + "\n"))
		_, _ = inW.Write([]byte(`{"jsonrpc":"2.0","id":"` + bigID + `","method":"ping"}` + "\n"))
		time.Sleep(40 * time.Millisecond)

		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("expected nil on context cancel with stalled stdout, got %v", err)
			}
		case <-time.After(600 * time.Millisecond):
			t.Fatal("ServeStdio hung on context cancel when stdout pipe was stalled")
		}
	})

	t.Run("L01 strict init/meta/cursor, L03 non-JSON whitespace, L04 exact integral parsing", func(t *testing.T) {
		srv := newMCPTestServer(t, nil)
		client := embalses.NewClient(embalses.WithBaseURL(srv.URL), embalses.WithHTTPClient(srv.Client()), embalses.WithRetryDelay(0))

		input := strings.Join([]string{
			// L01: missing clientInfo.version, numeric version, duplicate key in capabilities.
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"audit"}}}`,
			`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"audit","version":1}}}`,
			`{"jsonrpc":"2.0","id":3,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"sampling":{},"sampling":{}},"clientInfo":{"name":"audit","version":"1.0"}}}`,
			// Valid initialize (id=4).
			`{"jsonrpc":"2.0","id":4,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"audit","version":"1.0"}}}`,
			// L01: ping with invalid _meta, tools/list with cursor:null, tools/call with invalid _meta.
			`{"jsonrpc":"2.0","id":5,"method":"ping","params":{"_meta":9}}`,
			`{"jsonrpc":"2.0","id":6,"method":"tools/list","params":{"cursor":null}}`,
			`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"embalses_summary","arguments":{},"_meta":[]}}`,
			// L03: non-JSON whitespace prefixes (NBSP, VT, FF) -> -32700.
			"\xc2\xa0" + `{"jsonrpc":"2.0","id":8,"method":"ping"}`,
			"\x0b" + `{"jsonrpc":"2.0","id":9,"method":"ping"}`,
			"\x0c" + `{"jsonrpc":"2.0","id":10,"method":"ping"}`,
			// L04: inexact / underflowing float arguments -> -32602; exact 1.0 and 1e0 -> OK.
			`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"embalses_list_reservoirs","arguments":{"limit":500.0000000000000001}}}`,
			`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"embalses_reservoir_history","arguments":{"reservoir":"93","weeks":-1e-500}}}`,
			`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"embalses_list_reservoirs","arguments":{"limit":1.0}}}`,
			`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"embalses_reservoir_history","arguments":{"reservoir":"93","weeks":1e0}}}`,
		}, "\n") + "\n"

		var out bytes.Buffer
		if err := ServeStdio(context.Background(), client, "0.1.0-test", strings.NewReader(input), &out); err != nil {
			t.Fatalf("ServeStdio failed: %v", err)
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != 14 {
			t.Fatalf("expected 14 responses, got %d:\n%s", len(lines), out.String())
		}

		parseErrs := 0
		byID := map[int]map[string]any{}
		for _, line := range lines {
			var m map[string]any
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				t.Fatalf("invalid JSON response %q: %v", line, err)
			}
			if m["id"] == nil {
				if int(m["error"].(map[string]any)["code"].(float64)) == -32700 {
					parseErrs++
				}
				continue
			}
			byID[int(m["id"].(float64))] = m
		}
		if parseErrs != 3 {
			t.Fatalf("L03: expected 3 parse errors (-32700) for non-JSON whitespace, got %d:\n%s", parseErrs, out.String())
		}
		for _, id := range []int{1, 2, 3, 5, 6, 7, 11, 12} {
			errObj, ok := byID[id]["error"].(map[string]any)
			if !ok || int(errObj["code"].(float64)) != -32602 {
				t.Fatalf("id=%d expected -32602, got %+v", id, byID[id])
			}
		}
		for _, id := range []int{4, 13, 14} {
			if byID[id]["error"] != nil {
				t.Fatalf("id=%d expected success, got %+v", id, byID[id])
			}
		}
	})
}
