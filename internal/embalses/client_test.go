package embalses

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNormalizeAndAuditRegressions(t *testing.T) {
	t.Run("H02 Consuntivo with positive energy capacity emits GWh; null/0-capacity omitted", func(t *testing.T) {
		bornos, err := normalizeReservoir(rawFeature{
			Attributes: rawAttributes{
				EmbalseID:         58,
				EmbalseNombre:     "Bornos",
				AmbitoID:          15,
				AmbitoNombre:      "Guadalete-Barbate",
				AguaActual:        NullableFloat{Value: 112, Valid: true},
				AguaTotal:         NullableFloat{Value: 200, Valid: true},
				PorcentajeReserva: NullableFloat{Value: 56, Valid: true},
				Uso:               "Consuntivo",
				ElectricoFlag:     0,
				EnergiaActual:     NullableFloat{Value: 10, Valid: true},
				EnergiaTotal:      NullableFloat{Value: 18, Valid: true},
				PorcentajeEnergia: NullableFloat{Value: 55.56, Valid: true},
				Fecha:             NullableInt64{Value: 1797292800000, Valid: true},
				BoletinAnyo:       2026,
				BoletinNum:        50,
			},
		})
		if err != nil {
			t.Fatalf("normalizeReservoir(Bornos) failed: %v", err)
		}
		if bornos.Hydroelectric || bornos.EnergyActualGWh == nil || *bornos.EnergyActualGWh != 10 || bornos.EnergyTotalGWh == nil || *bornos.EnergyTotalGWh != 18 {
			t.Fatalf("H02: Bornos Consuntivo energy missing: %+v", bornos)
		}

		// Genuine 0 GWh actual with positive energy capacity is preserved.
		zeroGWh, err := normalizeReservoir(rawFeature{
			Attributes: rawAttributes{
				EmbalseID:     279,
				EmbalseNombre: "ZeroEnergy",
				AmbitoID:      1,
				AmbitoNombre:  "Miño - Sil",
				AguaActual:    NullableFloat{Value: 10, Valid: true},
				AguaTotal:     NullableFloat{Value: 50, Valid: true},
				Uso:           "Consuntivo",
				EnergiaActual: NullableFloat{Value: 0, Valid: true},
				EnergiaTotal:  NullableFloat{Value: 20, Valid: true},
				Fecha:         NullableInt64{Value: 1797292800000, Valid: true},
			},
		})
		if err != nil || zeroGWh.EnergyActualGWh == nil || *zeroGWh.EnergyActualGWh != 0 {
			t.Fatalf("H02: genuine 0 GWh actual must be preserved: %+v %v", zeroGWh, err)
		}

		// La Muela (null actual, 0 capacity) omits energy fields cleanly.
		laMuela, err := normalizeReservoir(rawFeature{
			Attributes: rawAttributes{
				EmbalseID:     179,
				EmbalseNombre: "La Muela",
				AmbitoID:      8,
				AmbitoNombre:  "Júcar",
				AguaActual:    NullableFloat{Value: 10, Valid: true},
				AguaTotal:     NullableFloat{Value: 20, Valid: true},
				Uso:           "Consuntivo",
				EnergiaTotal:  NullableFloat{Value: 0, Valid: true},
				Fecha:         NullableInt64{Value: 1797292800000, Valid: true},
			},
		})
		if err != nil || laMuela.EnergyActualGWh != nil || laMuela.EnergyTotalGWh != nil {
			t.Fatalf("H02: zero-capacity energy sentinel must be omitted: %+v %v", laMuela, err)
		}
	})

	t.Run("L04 ParseExactJSONInt64 preserves exact large integers and rejects float fractions, overflow, and underflow", func(t *testing.T) {
		for _, bad := range []string{"1e20", "500.0000000000000001", "-1e-500", "+1"} {
			if _, err := ParseExactJSONInt64([]byte(bad)); err == nil {
				t.Fatalf("L04: expected error for %q", bad)
			}
		}
		for _, okCase := range []struct {
			raw  string
			want int64
		}{{"1.0", 1}, {"1e0", 1}, {"9007199254740993.0", 9007199254740993}, {"1797292800000", 1797292800000}} {
			got, err := ParseExactJSONInt64([]byte(okCase.raw))
			if err != nil || got != okCase.want {
				t.Fatalf("L04: %q got (%d, %v), want %d", okCase.raw, got, err, okCase.want)
			}
		}
	})

	t.Run("L07 parseRetryAfter rejects int64 overflow wrap and +0", func(t *testing.T) {
		now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
		for _, bad := range []string{"9223372037", "+0", "6", "-1"} {
			if _, ok := parseRetryAfter(bad, now); ok {
				t.Fatalf("L07: %q must be rejected", bad)
			}
		}
		if d, ok := parseRetryAfter("3", now); !ok || d != 3*time.Second {
			t.Fatalf("L07: expected 3s, got (%v, %v)", d, ok)
		}
	})

	t.Run("L08 ValidateBaseURL rejects empty query/fragment/port and non-literal loopback", func(t *testing.T) {
		for _, bad := range []string{
			"http://127.0.0.1:8080?",
			"http://127.0.0.1:8080#",
			"http://127.0.0.1:",
			"http://127.42.0.1:8080",
			"http://u:SECRET@127.0.0.1:8080",
		} {
			if _, err := ValidateBaseURL("EMBALSES_BASE_URL", bad, true); err == nil {
				t.Fatalf("L08: expected error for %q", bad)
			}
		}
		if _, err := ValidateBaseURL("EMBALSES_BASE_URL", "http://127.0.0.1:8080", true); err != nil {
			t.Fatalf("L08: valid loopback rejected: %v", err)
		}
	})
}

func TestClientAuditRegressions(t *testing.T) {
	var seenWhere atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Embalses_Mapa/FeatureServer/0/query":
			_, _ = w.Write([]byte(`{
				"features": [
					{
						"attributes": {
							"EMBALSE_ID": 179, "embalse_nombre": "La Muela",
							"ambito_id": 8, "ambito_nombre": "Júcar",
							"agua_actual": 10, "agua_total": 20,
							"Porcentaje_Reserva": 50, "Variacion_Reserva": 0, "Variacion_Porcentaje": 0,
							"Uso": "Consuntivo", "electrico_flag": 0, "energia_actual": null, "energia_total": 0,
							"fecha": 1797292800000, "boletin_anyo": 2026, "boletin_num": 50
						}
					},
					{
						"attributes": {
							"EMBALSE_ID": 27, "embalse_nombre": "Arcos de la Frontera",
							"ambito_id": 15, "ambito_nombre": "Guadalete-Barbate",
							"agua_actual": 13, "agua_total": 14,
							"Porcentaje_Reserva": 92.85714285714286, "Variacion_Reserva": 0, "Variacion_Porcentaje": 0,
							"Uso": "Consuntivo", "electrico_flag": 0,
							"fecha": 1797292800000, "boletin_anyo": 2026, "boletin_num": 50
						}
					}
				]
			}`))
		case "/Embalses_Total/FeatureServer/0/query":
			where := r.URL.Query().Get("where")
			seenWhere.Store(where)
			switch {
			case strings.Contains(where, "EMBALSE_ID=179") && strings.Contains(where, "boletin_num=50"):
				// H03: La Muela 2024 row has contradictory 11/20 hm3 (55%) vs Porcentaje_Reserva=85%!
				_, _ = w.Write([]byte(`{
					"features": [
						{"attributes": {"EMBALSE_ID": 179, "embalse_nombre": "La Muela", "ambito_id": 8, "ambito_nombre": "Júcar", "agua_actual": 13, "agua_total": 20, "Porcentaje_Reserva": 65, "fecha": 1765843200000, "boletin_anyo": 2025, "boletin_num": 50}},
						{"attributes": {"EMBALSE_ID": 179, "embalse_nombre": "La Muela", "ambito_id": 8, "ambito_nombre": "Júcar", "agua_actual": 11, "agua_total": 20, "Porcentaje_Reserva": 85, "fecha": 1733788800000, "boletin_anyo": 2024, "boletin_num": 50}}
					]
				}`))
			case strings.Contains(where, "EMBALSE_ID=27") && strings.Contains(where, "boletin_num=50"):
				// L05: 9 rows at 13/14 and 1 row at 12/14 -> exact unrounded mean is 92.142857% -> 92.14% (not 92.15%).
				_, _ = w.Write([]byte(`{
					"features": [
						{"attributes": {"EMBALSE_ID": 27, "agua_actual": 13, "agua_total": 14, "Porcentaje_Reserva": 92.85714285714286, "fecha": 1765843200000, "boletin_anyo": 2025, "boletin_num": 50}},
						{"attributes": {"EMBALSE_ID": 27, "agua_actual": 13, "agua_total": 14, "Porcentaje_Reserva": 92.85714285714286, "fecha": 1733788800000, "boletin_anyo": 2024, "boletin_num": 50}},
						{"attributes": {"EMBALSE_ID": 27, "agua_actual": 13, "agua_total": 14, "Porcentaje_Reserva": 92.85714285714286, "fecha": 1702339200000, "boletin_anyo": 2023, "boletin_num": 50}},
						{"attributes": {"EMBALSE_ID": 27, "agua_actual": 13, "agua_total": 14, "Porcentaje_Reserva": 92.85714285714286, "fecha": 1670889600000, "boletin_anyo": 2022, "boletin_num": 50}},
						{"attributes": {"EMBALSE_ID": 27, "agua_actual": 13, "agua_total": 14, "Porcentaje_Reserva": 92.85714285714286, "fecha": 1639440000000, "boletin_anyo": 2021, "boletin_num": 50}},
						{"attributes": {"EMBALSE_ID": 27, "agua_actual": 13, "agua_total": 14, "Porcentaje_Reserva": 92.85714285714286, "fecha": 1607990400000, "boletin_anyo": 2020, "boletin_num": 50}},
						{"attributes": {"EMBALSE_ID": 27, "agua_actual": 13, "agua_total": 14, "Porcentaje_Reserva": 92.85714285714286, "fecha": 1575936000000, "boletin_anyo": 2019, "boletin_num": 50}},
						{"attributes": {"EMBALSE_ID": 27, "agua_actual": 13, "agua_total": 14, "Porcentaje_Reserva": 92.85714285714286, "fecha": 1544486400000, "boletin_anyo": 2018, "boletin_num": 50}},
						{"attributes": {"EMBALSE_ID": 27, "agua_actual": 13, "agua_total": 14, "Porcentaje_Reserva": 92.85714285714286, "fecha": 1513036800000, "boletin_anyo": 2017, "boletin_num": 50}},
						{"attributes": {"EMBALSE_ID": 27, "agua_actual": 12, "agua_total": 14, "Porcentaje_Reserva": 85.71428571428571, "fecha": 1481587200000, "boletin_anyo": 2016, "boletin_num": 50}}
					]
				}`))
			case strings.Contains(where, "EMBALSE_ID=83"):
				// M05: historical-only reservoir Castilseras (not in current Embalses_Mapa).
				_, _ = w.Write([]byte(`{
					"features": [
						{"attributes": {"EMBALSE_ID": 83, "embalse_nombre": "Castilseras", "ambito_id": 4, "ambito_nombre": "Guadiana", "agua_actual": 5, "agua_total": 5, "Porcentaje_Reserva": 100, "fecha": 1481587200000, "boletin_anyo": 2016, "boletin_num": 50}}
					]
				}`))
			case strings.Contains(where, "EMBALSE_ID=126"):
				// M03: El Naranjero zero-capacity observation preserved with quality warning.
				_, _ = w.Write([]byte(`{
					"features": [
						{"attributes": {"EMBALSE_ID": 126, "embalse_nombre": "El Naranjero", "ambito_id": 8, "ambito_nombre": "Júcar", "agua_actual": 18, "agua_total": 0, "Porcentaje_Reserva": null, "fecha": 642729600000, "boletin_anyo": 1990, "boletin_num": 20}}
					]
				}`))
			default:
				_, _ = w.Write([]byte(`{"features": []}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(WithBaseURL(srv.URL), WithHTTPClient(srv.Client()), WithRetryDelay(0))
	ctx := context.Background()

	// H01 & M05: History pushes UTC date range into `where` and works for historical-only ID 83.
	ref83, err := c.ResolveHistoryTarget(ctx, "83")
	if err != nil || ref83.ID != 83 || ref83.InCurrentBulletin {
		t.Fatalf("M05 ResolveHistoryTarget(83) failed: %+v %v", ref83, err)
	}
	h83, err := c.History(ctx, ref83, HistoryOptions{Weeks: 52, From: "2016-01-01", To: "2016-12-31"})
	if err != nil || len(h83.Points) != 1 || h83.Reservoir.Name != "Castilseras" {
		t.Fatalf("H01/M05 History(83) failed: %+v %v", h83, err)
	}
	whereStr, _ := seenWhere.Load().(string)
	if !strings.Contains(whereStr, "DATE '2016-01-01'") || !strings.Contains(whereStr, "DATE '2017-01-01'") {
		t.Fatalf("H01: expected UTC date range pushed into where clause, got %q", whereStr)
	}

	// M03: Zero-capacity historical observation is preserved with nil ReservePercent + quality warning.
	h126, err := c.History(ctx, ReservoirRef{ID: 126}, HistoryOptions{Weeks: 52, From: "1990-05-15", To: "1990-05-15"})
	if err != nil || len(h126.Points) != 1 || h126.Points[0].ReservePercent != nil || !h126.Points[0].InconsistentSourceRow {
		t.Fatalf("M03 zero-capacity row not preserved honestly: %+v %v", h126, err)
	}

	// H03: CompareYears excludes inconsistent 2024 La Muela row from mean and reports it explicitly.
	laMuela, err := c.ResolveReservoir(ctx, "179")
	if err != nil {
		t.Fatalf("ResolveReservoir(179) failed: %v", err)
	}
	cmp179, err := c.CompareYears(ctx, laMuela, 2)
	if err != nil {
		t.Fatalf("CompareYears(179) failed: %v", err)
	}
	if len(cmp179.PriorYears) != 1 || len(cmp179.ExcludedYears) != 1 || cmp179.ExcludedYears[0].Year != 2024 {
		t.Fatalf("H03: inconsistent 2024 row must be excluded from mean: %+v", cmp179)
	}
	if cmp179.MeanReservePct == nil || *cmp179.MeanReservePct != 65 {
		t.Fatalf("H03: mean should reflect only consistent 2025 row (65%%), got %+v", cmp179.MeanReservePct)
	}

	// L05: Unrounded averaging yields 92.14% (not double-rounded 92.15%).
	arcos, err := c.ResolveReservoir(ctx, "27")
	if err != nil {
		t.Fatalf("ResolveReservoir(27) failed: %v", err)
	}
	cmp27, err := c.CompareYears(ctx, arcos, 10)
	if err != nil || cmp27.MeanReservePct == nil || *cmp27.MeanReservePct != 92.14 {
		t.Fatalf("L05: expected single-rounded mean 92.14%%, got %+v %v", cmp27, err)
	}

	// M06: Invalid date range fails BEFORE any HTTP I/O.
	var zeroCalls atomic.Int32
	ioSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		zeroCalls.Add(1)
	}))
	defer ioSrv.Close()
	cNoIO := NewClient(WithBaseURL(ioSrv.URL), WithHTTPClient(ioSrv.Client()), WithRetryDelay(0))
	if _, err := cNoIO.History(ctx, ReservoirRef{ID: 93}, HistoryOptions{From: "2026-02-30"}); !errors.As(err, new(*ValidationError)) || zeroCalls.Load() != 0 {
		t.Fatalf("M06: invalid date must fail before HTTP I/O: calls=%d err=%v", zeroCalls.Load(), err)
	}

	// M09: Malformed redirect Location fails without retry and never echoes canary/credentials.
	var redirCalls atomic.Int32
	badRedir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirCalls.Add(1)
		w.Header().Set("Location", "/bad%ZZ?q=audit-canary-secret")
		w.WriteHeader(http.StatusFound)
	}))
	defer badRedir.Close()
	cRedir := NewClient(WithBaseURL(badRedir.URL), WithHTTPClient(badRedir.Client()), WithRetryDelay(0))
	if _, err := cRedir.AllReservoirs(ctx); err == nil || redirCalls.Load() != 1 || strings.Contains(err.Error(), "audit-canary-secret") {
		t.Fatalf("M09: malformed redirect must fail in 1 attempt without leaking URL: calls=%d err=%v", redirCalls.Load(), err)
	}

	// M02: Missing features array ({}) fails as *UpstreamError, not NotFoundError.
	badJSONSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer badJSONSrv.Close()
	cBadJSON := NewClient(WithBaseURL(badJSONSrv.URL), WithHTTPClient(badJSONSrv.Client()), WithRetryDelay(0))
	if _, err := cBadJSON.History(ctx, ReservoirRef{ID: 93}, HistoryOptions{Weeks: 5}); !errors.As(err, new(*UpstreamError)) {
		t.Fatalf("M03: missing features array must return *UpstreamError, got %T (%v)", err, err)
	}

	// M01: Small 0.04 hm3 duplicate discrepancy must fail with exact field name (not silently merge).
	var exactDupCheck []rawFeature
	_ = json.Unmarshal([]byte(`[
		{"attributes":{"EMBALSE_ID":93,"agua_actual":33.00,"agua_total":45,"Porcentaje_Reserva":73.33,"fecha":1797292800000}},
		{"attributes":{"EMBALSE_ID":93,"agua_actual":33.04,"agua_total":45,"Porcentaje_Reserva":73.33,"fecha":1797292800000}}
	]`), &exactDupCheck)
	if _, err := normalizeHistoryFeatures(ReservoirRef{ID: 93}, exactDupCheck, HistoryOptions{Weeks: 5}, time.Time{}, time.Time{}); err == nil || !strings.Contains(err.Error(), "agua_actual") {
		t.Fatalf("M01: 0.04 hm3 discrepancy must fail naming agua_actual, got %v", err)
	}
}

func TestClientLive(t *testing.T) {
	if testing.Short() || os.Getenv("EMBALSES_LIVE") != "1" {
		t.Skip("set EMBALSES_LIVE=1 and omit -short to run live MITECO ArcGIS REST tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	c := NewClient()
	sum, err := c.Summary(ctx, "")
	if err != nil || sum.ReservoirCount < 300 || sum.WaterTotalHm3 <= 0 {
		t.Fatalf("live Summary failed: %+v %v", sum, err)
	}
	// H02 live check: Bornos (58, Consuntivo) preserves GWh.
	bornos, err := c.ResolveReservoir(ctx, "58")
	if err != nil || bornos.EnergyTotalGWh == nil || *bornos.EnergyTotalGWh <= 0 {
		t.Fatalf("H02 live Bornos GWh failed: %+v %v", bornos, err)
	}
	// H01 live check: 1990-2000 bounded history with default weeks=52 returns 52 points in 2000!
	ref93, err := c.ResolveHistoryTarget(ctx, "93")
	if err != nil {
		t.Fatalf("live ResolveHistoryTarget(93) failed: %v", err)
	}
	h93, err := c.History(ctx, ref93, HistoryOptions{Weeks: 52, From: "1990-01-01", To: "2000-12-31"})
	if err != nil || len(h93.Points) != 52 || !strings.HasPrefix(h93.Points[0].Date, "2000-") {
		t.Fatalf("H01 live old-range history failed: len=%d first=%+v err=%v", len(h93.Points), h93.Points, err)
	}
	// M05 live check: historical-only Castilseras (83) returns 2016 data.
	ref83, err := c.ResolveHistoryTarget(ctx, "83")
	if err != nil {
		t.Fatalf("M05 live ResolveHistoryTarget(83) failed: %v", err)
	}
	h83, err := c.History(ctx, ref83, HistoryOptions{Weeks: 52, From: "2016-12-13", To: "2016-12-13"})
	if err != nil || len(h83.Points) != 1 {
		t.Fatalf("M05 live Castilseras (83) failed: %+v %v", h83, err)
	}
}
