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

func TestNormalizeAndHelpers(t *testing.T) {
	t.Run("FoldText normalizes NFC and NFD Spanish diacritics identically", func(t *testing.T) {
		if FoldText("Miño - Sil") != "mino - sil" {
			t.Fatalf("NFC fold failed: %q", FoldText("Miño - Sil"))
		}
		if FoldText("Min\u0303o - Sil") != "mino - sil" {
			t.Fatalf("NFD fold failed: %q", FoldText("Min\u0303o - Sil"))
		}
		if FoldText("Celemín") != FoldText("Celemi\u0301n") {
			t.Fatalf("NFC/NFD mismatch")
		}
	})

	t.Run("NullableFloat distinguishes null from genuine 0.0", func(t *testing.T) {
		var nullV, zeroV NullableFloat
		if err := json.Unmarshal([]byte(`null`), &nullV); err != nil || nullV.Valid {
			t.Fatalf("null should be invalid: %+v %v", nullV, err)
		}
		if err := json.Unmarshal([]byte(`0`), &zeroV); err != nil || !zeroV.Valid || zeroV.Value != 0 {
			t.Fatalf("zero should be valid 0: %+v %v", zeroV, err)
		}
	})

	t.Run("Hydroelectric fields omitted on Consuntivo and preserved on Hidroeléctrico", func(t *testing.T) {
		cons, err := normalizeReservoir(rawFeature{
			Attributes: rawAttributes{
				EmbalseID:         93,
				EmbalseNombre:     "Celemín",
				AmbitoID:          15,
				AmbitoNombre:      "Guadalete-Barbate",
				AguaActual:        NullableFloat{Value: 33, Valid: true},
				AguaTotal:         NullableFloat{Value: 45, Valid: true},
				PorcentajeReserva: NullableFloat{Value: 73.333333, Valid: true},
				VariacionReserva:  NullableFloat{Value: 0, Valid: true},
				VariacionPorc:     NullableFloat{Value: 0, Valid: true},
				Uso:               "Consuntivo",
				ElectricoFlag:     0,
				EnergiaTotal:      NullableFloat{Value: 0, Valid: true},
				Fecha:             NullableInt64{Value: 1797292800000, Valid: true},
				BoletinAnyo:       2026,
				BoletinNum:        50,
			},
			Geometry: &rawGeometry{X: NullableFloat{Value: -5.777, Valid: true}, Y: NullableFloat{Value: 36.299, Valid: true}},
		})
		if err != nil {
			t.Fatalf("normalizeReservoir failed: %v", err)
		}
		if cons.Hydroelectric || cons.EnergyActualGWh != nil || cons.EnergyTotalGWh != nil {
			t.Fatalf("Consuntivo reservoir must omit energy fields: %+v", cons)
		}
		if cons.BulletinDate != "2026-12-15" || cons.Latitude == nil || *cons.Latitude != 36.299 {
			t.Fatalf("unexpected metadata/coords: %+v", cons)
		}

		hydro, err := normalizeReservoir(rawFeature{
			Attributes: rawAttributes{
				EmbalseID:         237,
				EmbalseNombre:     "Portodemouros",
				AmbitoID:          14,
				AmbitoNombre:      "Galicia Costa",
				AguaActual:        NullableFloat{Value: 87, Valid: true},
				AguaTotal:         NullableFloat{Value: 297, Valid: true},
				PorcentajeReserva: NullableFloat{Value: 29.2929, Valid: true},
				Uso:               "Hidroeléctrico",
				ElectricoFlag:     1,
				EnergiaActual:     NullableFloat{Value: 4, Valid: true},
				EnergiaTotal:      NullableFloat{Value: 39, Valid: true},
				PorcentajeEnergia: NullableFloat{Value: 10.2564, Valid: true},
				Fecha:             NullableInt64{Value: 1797292800000, Valid: true},
				BoletinAnyo:       2026,
				BoletinNum:        50,
			},
		})
		if err != nil {
			t.Fatalf("normalizeReservoir(hydro) failed: %v", err)
		}
		if !hydro.Hydroelectric || hydro.EnergyActualGWh == nil || *hydro.EnergyActualGWh != 4 || hydro.EnergyTotalGWh == nil || *hydro.EnergyTotalGWh != 39 {
			t.Fatalf("Hydroelectric reservoir must preserve GWh fields: %+v", hydro)
		}
	})
}

func TestClientEndpointsAndGuards(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/Embalses_Mapa/FeatureServer/0/query":
			_, _ = w.Write([]byte(`{
				"features": [
					{
						"attributes": {
							"EMBALSE_ID": 93, "embalse_nombre": "Celemín",
							"ambito_id": 15, "ambito_nombre": "Guadalete-Barbate",
							"agua_actual": 33, "agua_total": 45,
							"Porcentaje_Reserva": 73.333333, "Variacion_Reserva": 2, "Variacion_Porcentaje": 4.4444,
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
							"Porcentaje_Reserva": 29.2929, "Variacion_Reserva": -9, "Variacion_Porcentaje": -3.0303,
							"Uso": "Hidroeléctrico", "electrico_flag": 1, "energia_actual": 4, "energia_total": 39, "Porcentaje_Energia": 10.2564,
							"fecha": 1797292800000, "boletin_anyo": 2026, "boletin_num": 50
						},
						"geometry": {"x": -8.17, "y": 42.85}
					}
				]
			}`))
		case r.URL.Path == "/Embalses_Total/FeatureServer/0/query":
			where := r.URL.Query().Get("where")
			if strings.Contains(where, "EMBALSE_ID=93") {
				// Includes exact duplicate week (2026-12-08) as observed in live MITECO Embalses_Total!
				_, _ = w.Write([]byte(`{
					"features": [
						{"attributes": {"EMBALSE_ID": 93, "embalse_nombre": "Celemín", "ambito_id": 15, "ambito_nombre": "Guadalete-Barbate", "agua_actual": 33, "agua_total": 45, "Porcentaje_Reserva": 73.33, "Variacion_Reserva": 0, "fecha": 1797292800000, "boletin_anyo": 2026, "boletin_num": 50}},
						{"attributes": {"EMBALSE_ID": 93, "embalse_nombre": "Celemín", "ambito_id": 15, "ambito_nombre": "Guadalete-Barbate", "agua_actual": 33, "agua_total": 45, "Porcentaje_Reserva": 73.33, "Variacion_Reserva": 0, "fecha": 1796688000000, "boletin_anyo": 2026, "boletin_num": 49}},
						{"attributes": {"EMBALSE_ID": 93, "embalse_nombre": "Celemín", "ambito_id": 15, "ambito_nombre": "Guadalete-Barbate", "agua_actual": 33, "agua_total": 45, "Porcentaje_Reserva": 73.33, "Variacion_Reserva": 0, "fecha": 1796688000000, "boletin_anyo": 2026, "boletin_num": 49}},
						{"attributes": {"EMBALSE_ID": 93, "embalse_nombre": "Celemín", "ambito_id": 15, "ambito_nombre": "Guadalete-Barbate", "agua_actual": 25, "agua_total": 45, "Porcentaje_Reserva": 55.56, "Variacion_Reserva": 1, "fecha": 1765843200000, "boletin_anyo": 2025, "boletin_num": 50}},
						{"attributes": {"EMBALSE_ID": 93, "embalse_nombre": "Celemín", "ambito_id": 15, "ambito_nombre": "Guadalete-Barbate", "agua_actual": 20, "agua_total": 45, "Porcentaje_Reserva": 44.44, "Variacion_Reserva": -1, "fecha": 1734393600000, "boletin_anyo": 2024, "boletin_num": 50}}
					]
				}`))
				return
			}
			_, _ = w.Write([]byte(`{"features": []}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := NewClient(WithBaseURL(srv.URL), WithHTTPClient(srv.Client()), WithRetryDelay(0))
	ctx := context.Background()

	// National summary aggregates cleanly.
	sum, err := c.Summary(ctx, "")
	if err != nil || sum.ReservoirCount != 2 || sum.WaterActualHm3 != 120 || sum.WaterTotalHm3 != 342 {
		t.Fatalf("Summary failed: %+v %v", sum, err)
	}

	// Basins returns both basins sorted cleanly.
	basins, err := c.Basins(ctx, "")
	if err != nil || len(basins) != 2 {
		t.Fatalf("Basins failed: %+v %v", basins, err)
	}

	// ResolveReservoir supports accent-insensitive name and numeric ID.
	res, err := c.ResolveReservoir(ctx, "celemin")
	if err != nil || res.ID != 93 {
		t.Fatalf("ResolveReservoir('celemin') failed: %+v %v", res, err)
	}
	resByID, err := c.ResolveReservoir(ctx, "237")
	if err != nil || resByID.ID != 237 || !resByID.Hydroelectric {
		t.Fatalf("ResolveReservoir('237') failed: %+v %v", resByID, err)
	}

	// History deduplicates identical week rows cleanly.
	hist, err := c.History(ctx, res, HistoryOptions{Weeks: 10})
	if err != nil || len(hist.Points) != 4 {
		t.Fatalf("History deduplication failed (want 4 unique weeks, got %d): %+v %v", len(hist.Points), hist, err)
	}

	// Compare matches bulletin week 50 across prior years (2025 + 2024 -> avg 22.5 hm3).
	cmp, err := c.CompareYears(ctx, res, 10)
	if err != nil || len(cmp.PriorYears) != 2 || cmp.MeanWaterHm3 == nil || *cmp.MeanWaterHm3 != 22.5 {
		t.Fatalf("CompareYears failed: %+v %v", cmp, err)
	}

	// ArcGIS HTTP 200 {"error": ...} must fail as *UpstreamError, never empty success.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Unable to complete operation."}}`))
	}))
	defer errSrv.Close()
	cErr := NewClient(WithBaseURL(errSrv.URL), WithHTTPClient(errSrv.Client()), WithRetryDelay(0))
	if _, err := cErr.AllReservoirs(ctx); !errors.As(err, new(*UpstreamError)) {
		t.Fatalf("ArcGIS HTTP 200 error must return *UpstreamError, got %T (%v)", err, err)
	}

	// Base URL with credentials must fail with ValidationError without leaking secret.
	cBad := NewClient(WithBaseURL("http://u:SECRET@127.0.0.1:9999"))
	if _, err := cBad.AllReservoirs(ctx); !errors.As(err, new(*ValidationError)) || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("expected sanitized ValidationError for userinfo URL, got %T (%v)", err, err)
	}

	// 429 block stops immediately without retrying.
	var calls atomic.Int32
	blockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer blockSrv.Close()
	cBlock := NewClient(WithBaseURL(blockSrv.URL), WithHTTPClient(blockSrv.Client()), WithRetryDelay(0))
	_, err = cBlock.AllReservoirs(ctx)
	var ue *UpstreamError
	if !errors.As(err, &ue) || !ue.Blocked || calls.Load() != 1 {
		t.Fatalf("expected immediate 429 block with 1 call: calls=%d err=%v", calls.Load(), err)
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
	res, err := c.ResolveReservoir(ctx, "celemin")
	if err != nil || res.ID <= 0 {
		t.Fatalf("live ResolveReservoir failed: %+v %v", res, err)
	}
	hist, err := c.History(ctx, res, HistoryOptions{Weeks: 8})
	if err != nil || len(hist.Points) == 0 {
		t.Fatalf("live History failed: %+v %v", hist, err)
	}
	cmp, err := c.CompareYears(ctx, res, 10)
	if err != nil || len(cmp.PriorYears) == 0 || cmp.MeanWaterHm3 == nil {
		t.Fatalf("live CompareYears failed: %+v %v", cmp, err)
	}
}
