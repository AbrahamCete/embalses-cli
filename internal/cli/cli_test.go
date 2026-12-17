package cli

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

	"github.com/AbrahamCete/embalses-cli/internal/embalses"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("no space left on device")
}

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Embalses_Mapa/FeatureServer/0/query":
			_, _ = w.Write([]byte(`{
				"features": [
					{
						"attributes": {
							"EMBALSE_ID": 93, "embalse_nombre": "Celemín \u001b[31m\u202e(Cádiz)\u202c\u001b[0m",
							"ambito_id": 15, "ambito_nombre": "Guadalete-Barbate",
							"agua_actual": 33, "agua_total": 45,
							"Porcentaje_Reserva": 73.33, "Variacion_Reserva": 2, "Variacion_Porcentaje": 4.44,
							"Uso": "Consuntivo", "electrico_flag": 0, "energia_actual": null, "energia_total": 0,
							"fecha": 1797292800000, "boletin_anyo": 2026, "boletin_num": 50
						},
						"geometry": {"x": -5.777, "y": 36.299}
					},
					{
						"attributes": {
							"EMBALSE_ID": 237, "embalse_nombre": "Portodemouros",
							"ambito_id": 14, "ambito_nombre": "Galicia Costa",
							"agua_actual": 87, "agua_total": 297,
							"Porcentaje_Reserva": 29.29, "Variacion_Reserva": -9, "Variacion_Porcentaje": -3.03,
							"Uso": "Hidroeléctrico", "electrico_flag": 1, "energia_actual": 4, "energia_total": 39, "Porcentaje_Energia": 10.26,
							"fecha": 1797292800000, "boletin_anyo": 2026, "boletin_num": 50
						},
						"geometry": {"x": -8.17, "y": 42.85}
					}
				]
			}`))
		case "/Embalses_Total/FeatureServer/0/query":
			where := r.URL.Query().Get("where")
			if strings.Contains(where, "boletin_anyo<2026") {
				_, _ = w.Write([]byte(`{
					"features": [
						{"attributes": {"EMBALSE_ID": 93, "embalse_nombre": "Celemín", "ambito_id": 15, "ambito_nombre": "Guadalete-Barbate", "agua_actual": 25, "agua_total": 45, "Porcentaje_Reserva": 55.56, "Variacion_Reserva": 1, "fecha": 1765843200000, "boletin_anyo": 2025, "boletin_num": 50}}
					]
				}`))
				return
			}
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

func runTestCLI(t *testing.T, srv *httptest.Server, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	client := embalses.NewClient(embalses.WithBaseURL(srv.URL), embalses.WithHTTPClient(srv.Client()), embalses.WithRetryDelay(0))
	app := &App{
		Version: "0.1.0-test",
		Client:  client,
		Stdin:   strings.NewReader(""),
		Stdout:  &stdout,
		Stderr:  &stderr,
		RunMCP: func(ctx context.Context, c *embalses.Client, in io.Reader, out io.Writer) error {
			_, _ = io.WriteString(out, "mcp-ok\n")
			return nil
		},
	}
	code := app.Run(context.Background(), args)
	return code, stdout.String(), stderr.String()
}

func TestCLICommandsAndValidation(t *testing.T) {
	srv := newTestServer(t)

	t.Run("summary, basins, list, show, history, compare, mcp, version", func(t *testing.T) {
		code, out, errOut := runTestCLI(t, srv, "summary")
		if code != ExitOK || errOut != "" {
			t.Fatalf("summary failed: code=%d err=%q", code, errOut)
		}
		var sum embalses.NationalSummary
		if err := json.Unmarshal([]byte(out), &sum); err != nil || sum.ReservoirCount != 2 {
			t.Fatalf("unexpected summary JSON: %v out=%q", err, out)
		}

		code, out, errOut = runTestCLI(t, srv, "basins", "--human")
		if code != ExitOK || errOut != "" || !strings.Contains(out, "Guadalete-Barbate") {
			t.Fatalf("basins --human failed: code=%d err=%q out=%q", code, errOut, out)
		}

		code, out, errOut = runTestCLI(t, srv, "list", "--use", "consuntivo", "--human")
		if code != ExitOK || errOut != "" {
			t.Fatalf("list --human failed: code=%d err=%q", code, errOut)
		}
		if strings.ContainsAny(out, "\x1b\u202e\u202c") {
			t.Fatalf("ANSI/BiDi leaked in human output: %q", out)
		}

		code, out, errOut = runTestCLI(t, srv, "show", "237", "--human")
		if code != ExitOK || errOut != "" || !strings.Contains(out, "Portodemouros") || !strings.Contains(out, "GWh") {
			t.Fatalf("show hydro --human failed: code=%d err=%q out=%q", code, errOut, out)
		}

		code, out, errOut = runTestCLI(t, srv, "history", "93", "--weeks", "10", "--human")
		if code != ExitOK || errOut != "" || !strings.Contains(out, "2026-12-15") {
			t.Fatalf("history failed: code=%d err=%q out=%q", code, errOut, out)
		}

		code, out, errOut = runTestCLI(t, srv, "compare", "93", "--years", "10", "--human")
		if code != ExitOK || errOut != "" || !strings.Contains(out, "2025") {
			t.Fatalf("compare failed: code=%d err=%q out=%q", code, errOut, out)
		}

		code, out, errOut = runTestCLI(t, srv, "mcp")
		if code != ExitOK || errOut != "" || strings.TrimSpace(out) != "mcp-ok" {
			t.Fatalf("mcp failed: code=%d err=%q out=%q", code, errOut, out)
		}

		code, out, errOut = runTestCLI(t, srv, "version")
		if code != ExitOK || errOut != "" || !strings.Contains(out, "0.1.0-test") {
			t.Fatalf("version failed: code=%d err=%q out=%q", code, errOut, out)
		}
	})

	t.Run("strict validation and stdout write error propagation", func(t *testing.T) {
		for _, tc := range [][]string{
			{"show"},
			{"show", "93", "extra"},
			{"summary", "--timeout", "0s"},
			{"list", "--search", "--human"},
			{"list", "--search", "--", "--human"},
			{"compare", "93", "--years", "0"},
			{"unknown"},
		} {
			if code, _, _ := runTestCLI(t, srv, tc...); code != ExitUsage {
				t.Fatalf("args %v: got exit %d, want ExitUsage (2)", tc, code)
			}
		}

		var stderr bytes.Buffer
		app := &App{Version: "0.1.0-test", Stdin: strings.NewReader(""), Stdout: failingWriter{}, Stderr: &stderr}
		if code := app.Run(context.Background(), []string{"version"}); code != ExitUpstream || stderr.Len() == 0 {
			t.Fatalf("stdout write failure must return ExitUpstream (1), got %d", code)
		}
	})
}

func TestCLIAuditRegressions(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/Embalses_Mapa/FeatureServer/0/query":
			_, _ = w.Write([]byte(`{
				"features": [
					{
						"attributes": {
							"EMBALSE_ID": 58, "embalse_nombre": "Bornos",
							"ambito_id": 15, "ambito_nombre": "Guadalete-Barbate",
							"agua_actual": 120, "agua_total": 200,
							"Porcentaje_Reserva": 60, "Variacion_Reserva": 1, "Variacion_Porcentaje": 0.5,
							"Uso": "Consuntivo", "electrico_flag": 0, "energia_actual": 10, "energia_total": 18, "Porcentaje_Energia": 55.56,
							"fecha": 1797292800000, "boletin_anyo": 2026, "boletin_num": 50
						}
					},
					{
						"attributes": {
							"EMBALSE_ID": 179, "embalse_nombre": "La Muela",
							"ambito_id": 10, "ambito_nombre": "Júcar",
							"agua_actual": 10, "agua_total": 20,
							"Porcentaje_Reserva": 50, "Variacion_Reserva": 0, "Variacion_Porcentaje": 0,
							"Uso": "Hidroeléctrico", "electrico_flag": 1, "energia_actual": null, "energia_total": 0,
							"fecha": 1797292800000, "boletin_anyo": 2026, "boletin_num": 50
						}
					}
				]
			}`))
		case "/Embalses_Total/FeatureServer/0":
			_, _ = w.Write([]byte(`{"objectIdField":"OBJECTID"}`))
		case "/Embalses_Total/FeatureServer/0/query":
			where := r.URL.Query().Get("where")
			switch {
			case strings.Contains(where, "EMBALSE_ID=83"):
				_, _ = w.Write([]byte(`{
					"features": [
						{"attributes": {"OBJECTID": 1, "EMBALSE_ID": 83, "embalse_nombre": "Castilseras", "ambito_id": 4, "ambito_nombre": "Guadiana", "agua_actual": 5, "agua_total": 5, "Porcentaje_Reserva": 100, "Variacion_Reserva": 0, "fecha": 1481587200000, "boletin_anyo": 2016, "boletin_num": 50}}
					]
				}`))
			case strings.Contains(where, "EMBALSE_ID=126"):
				_, _ = w.Write([]byte(`{
					"features": [
						{"attributes": {"OBJECTID": 2, "EMBALSE_ID": 126, "embalse_nombre": "El Naranjero", "ambito_id": 10, "ambito_nombre": "Júcar", "agua_actual": 18, "agua_total": 0, "Porcentaje_Reserva": null, "Variacion_Reserva": null, "fecha": 642729600000, "boletin_anyo": 1990, "boletin_num": 20}}
					]
				}`))
			case strings.Contains(where, "EMBALSE_ID=179"):
				_, _ = w.Write([]byte(`{
					"features": [
						{"attributes": {"OBJECTID": 3, "EMBALSE_ID": 179, "embalse_nombre": "La Muela", "ambito_id": 10, "ambito_nombre": "Júcar", "agua_actual": 13, "agua_total": 20, "Porcentaje_Reserva": 65, "Variacion_Reserva": 1, "fecha": 1765843200000, "boletin_anyo": 2025, "boletin_num": 50}},
						{"attributes": {"OBJECTID": 4, "EMBALSE_ID": 179, "embalse_nombre": "La Muela", "ambito_id": 10, "ambito_nombre": "Júcar", "agua_actual": 11, "agua_total": 20, "Porcentaje_Reserva": 85, "Variacion_Reserva": 3, "fecha": 1733788800000, "boletin_anyo": 2024, "boletin_num": 50}}
					]
				}`))
			default:
				_, _ = w.Write([]byte(`{"features":[]}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	t.Run("H02 consumptive reservoir displays energy in human mode", func(t *testing.T) {
		code, out, errOut := runTestCLI(t, srv, "show", "58", "--human")
		if code != ExitOK || errOut != "" {
			t.Fatalf("show 58 failed: code=%d err=%q", code, errOut)
		}
		if !strings.Contains(out, "Energy:") || !strings.Contains(out, "10.00 / 18.00 GWh (55.56%)") {
			t.Fatalf("expected Consuntivo energy line in human output, got:\n%s", out)
		}
	})

	t.Run("M05 historical-only reservoir ID works in history", func(t *testing.T) {
		code, out, errOut := runTestCLI(t, srv, "history", "83", "--from", "2016-12-13", "--to", "2016-12-13", "--human")
		if code != ExitOK || errOut != "" {
			t.Fatalf("history 83 failed: code=%d err=%q", code, errOut)
		}
		if !strings.Contains(out, "Castilseras") || !strings.Contains(out, "2016-12-13") {
			t.Fatalf("expected Castilseras historical output, got:\n%s", out)
		}
	})

	t.Run("M03 zero-capacity historical observation preserved with n/a and warning", func(t *testing.T) {
		code, out, errOut := runTestCLI(t, srv, "history", "126", "--from", "1990-05-15", "--to", "1990-05-15", "--human")
		if code != ExitOK || errOut != "" {
			t.Fatalf("history 126 failed: code=%d err=%q", code, errOut)
		}
		if !strings.Contains(out, "n/a") || !strings.Contains(out, "Warning:") {
			t.Fatalf("expected n/a percentage and Warning in human output, got:\n%s", out)
		}
	})

	t.Run("H03 inconsistent historical year marked and excluded in compare", func(t *testing.T) {
		code, out, errOut := runTestCLI(t, srv, "compare", "179", "--years", "2", "--human")
		if code != ExitOK || errOut != "" {
			t.Fatalf("compare 179 failed: code=%d err=%q", code, errOut)
		}
		if !strings.Contains(out, "Excluded inconsistent source years:") || !strings.Contains(out, "2024") || !strings.Contains(out, "Warning:") {
			t.Fatalf("expected excluded inconsistent year and warning in compare output, got:\n%s", out)
		}
	})

	t.Run("M06 invalid or explicitly empty date bounds fail before any HTTP I/O", func(t *testing.T) {
		before := hits.Load()
		cases := [][]string{
			{"history", "58", "--from", "2026-02-30"},
			{"history", "58", "--from="},
			{"history", "58", "--to="},
			{"history", "58", "--from", "2026-12-15", "--to", "2026-01-01"},
		}
		for _, args := range cases {
			code, _, _ := runTestCLI(t, srv, args...)
			if code != ExitUsage {
				t.Fatalf("args %v: got exit %d, want ExitUsage (2)", args, code)
			}
		}
		if after := hits.Load(); after != before {
			t.Fatalf("expected 0 HTTP requests on invalid history dates, got %d", after-before)
		}
	})

	t.Run("L09 uppercase boolean --human parity and help validation", func(t *testing.T) {
		code, _, errOut := runTestCLI(t, srv, "version", "--human=TRUE", "--bad")
		if code != ExitUsage || strings.HasPrefix(strings.TrimSpace(errOut), "{") {
			t.Fatalf("expected plain text error for --human=TRUE --bad, code=%d err=%q", code, errOut)
		}

		code, _, errOut = runTestCLI(t, srv, "version", "--human", "--human=FALSE", "--bad")
		if code != ExitUsage || !strings.HasPrefix(strings.TrimSpace(errOut), "{") {
			t.Fatalf("expected JSON error for --human --human=FALSE --bad, code=%d err=%q", code, errOut)
		}

		for _, args := range [][]string{{"help", "--bad"}, {"help", "made-up"}, {"help", "summary", "extra"}} {
			if code, _, _ := runTestCLI(t, srv, args...); code != ExitUsage {
				t.Fatalf("args %v: got exit %d, want ExitUsage (2)", args, code)
			}
		}

		code, out, errOut := runTestCLI(t, srv, "help", "history")
		if code != ExitOK || errOut != "" || !strings.Contains(out, "--weeks 52") {
			t.Fatalf("help history failed: code=%d err=%q out=%q", code, errOut, out)
		}
	})
}
