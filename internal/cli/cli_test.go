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
