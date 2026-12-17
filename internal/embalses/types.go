package embalses

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

const sourceMITECO = "MITECO — Boletín Hidrológico Nacional (ArcGIS FeatureServer)"

// NullableFloat unmarshals a JSON number, numeric string, or null without fabricating 0.
type NullableFloat struct {
	Value float64
	Valid bool
}

func (n *NullableFloat) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		n.Value = 0
		n.Valid = false
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return fmt.Errorf("invalid string number: %w", err)
		}
		s = strings.TrimSpace(s)
		if s == "" || strings.EqualFold(s, "null") || strings.EqualFold(s, "none") {
			n.Value = 0
			n.Valid = false
			return nil
		}
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("invalid numeric string %q", s)
		}
		n.Value = v
		n.Valid = true
		return nil
	}
	var v float64
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return fmt.Errorf("invalid numeric value: %w", err)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return fmt.Errorf("non-finite numeric value")
	}
	n.Value = v
	n.Valid = true
	return nil
}

// Ptr returns a fresh pointer when valid, or nil otherwise.
func (n NullableFloat) Ptr() *float64 {
	if !n.Valid {
		return nil
	}
	v := n.Value
	return &v
}

// NullableInt64 unmarshals a JSON integer (or epoch ms float) or null without fabricating 0.
type NullableInt64 struct {
	Value int64
	Valid bool
}

func (n *NullableInt64) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		n.Value = 0
		n.Valid = false
		return nil
	}
	if !bytes.ContainsAny(trimmed, ".eE") {
		v, err := strconv.ParseInt(string(trimmed), 10, 64)
		if err != nil {
			return fmt.Errorf("invalid integer value: %w", err)
		}
		n.Value = v
		n.Valid = true
		return nil
	}
	var f float64
	if err := json.Unmarshal(trimmed, &f); err != nil || math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
		return fmt.Errorf("invalid integer value")
	}
	n.Value = int64(f)
	n.Valid = true
	return nil
}

// ValidationError signals invalid caller arguments or configuration (CLI exit code 2).
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// NotFoundError signals that a reservoir, basin, or historical dataset was not found (CLI exit code 3).
type NotFoundError struct {
	Message string
}

func (e *NotFoundError) Error() string { return e.Message }

// AmbiguousMatchError signals that a name matched multiple reservoirs or basins (CLI exit code 3).
type AmbiguousMatchError struct {
	Kind         string      `json:"kind"` // "reservoir" or "basin"
	Query        string      `json:"query"`
	TotalMatches int         `json:"total_matches"`
	Candidates   []Candidate `json:"candidates"`
}

// Candidate summarizes one matching reservoir or basin inside an AmbiguousMatchError.
type Candidate struct {
	ID    int    `json:"id"`
	Name  string `json:"name"`
	Basin string `json:"basin,omitempty"`
}

func (e *AmbiguousMatchError) Error() string {
	total := e.TotalMatches
	if total < len(e.Candidates) {
		total = len(e.Candidates)
	}
	parts := make([]string, 0, min(len(e.Candidates), 5))
	for i, c := range e.Candidates {
		if i >= 5 {
			break
		}
		if c.Basin != "" {
			parts = append(parts, fmt.Sprintf("%s (%s, id=%d)", c.Name, c.Basin, c.ID))
		} else {
			parts = append(parts, fmt.Sprintf("%s (id=%d)", c.Name, c.ID))
		}
	}
	if total > len(e.Candidates) {
		return fmt.Sprintf("ambiguous %s %q (showing %d of %d matches): %s", e.Kind, e.Query, len(e.Candidates), total, strings.Join(parts, "; "))
	}
	return fmt.Sprintf("ambiguous %s %q (%d matches): %s", e.Kind, e.Query, total, strings.Join(parts, "; "))
}

// UpstreamError signals a network, HTTP, ArcGIS error, rate-limit, or contract error (CLI exit code 1).
type UpstreamError struct {
	Message    string
	StatusCode int
	Blocked    bool
	RetryAfter string
	Err        error
}

func (e *UpstreamError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return fmt.Sprintf("upstream error (HTTP %d)", e.StatusCode)
}

func (e *UpstreamError) Unwrap() error { return e.Err }

// Reservoir represents the latest MITECO weekly bulletin snapshot for one Spanish reservoir.
// Energy fields are omitted for non-hydroelectric (Consuntivo) reservoirs.
type Reservoir struct {
	ID              int      `json:"id"`
	Name            string   `json:"name"`
	BasinID         int      `json:"basin_id"`
	BasinName       string   `json:"basin_name"`
	Use             string   `json:"use"`
	Hydroelectric   bool     `json:"hydroelectric"`
	WaterActualHm3  float64  `json:"water_actual_hm3"`
	WaterTotalHm3   float64  `json:"water_total_hm3"`
	ReservePercent  float64  `json:"reserve_percent"`
	WeeklyDeltaHm3  *float64 `json:"weekly_delta_hm3,omitempty"`
	WeeklyDeltaPct  *float64 `json:"weekly_delta_pp,omitempty"`
	EnergyActualGWh *float64 `json:"energy_actual_gwh,omitempty"`
	EnergyTotalGWh  *float64 `json:"energy_total_gwh,omitempty"`
	EnergyPercent   *float64 `json:"energy_percent,omitempty"`
	Latitude        *float64 `json:"latitude,omitempty"`
	Longitude       *float64 `json:"longitude,omitempty"`
	BulletinDate    string   `json:"bulletin_date"`
	BulletinYear    int      `json:"bulletin_year"`
	BulletinWeek    int      `json:"bulletin_week"`
}

// BasinSummary aggregates reserve statistics across one Spanish river basin (ámbito).
type BasinSummary struct {
	ID             int      `json:"id"`
	Name           string   `json:"name"`
	ReservoirCount int      `json:"reservoir_count"`
	WaterActualHm3 float64  `json:"water_actual_hm3"`
	WaterTotalHm3  float64  `json:"water_total_hm3"`
	ReservePercent float64  `json:"reserve_percent"`
	WeeklyDeltaHm3 *float64 `json:"weekly_delta_hm3,omitempty"`
	WeeklyDeltaPct *float64 `json:"weekly_delta_pp,omitempty"`
	BulletinDate   string   `json:"bulletin_date,omitempty"`
}

// UseBreakdown summarizes water reserves for a single reservoir use category.
type UseBreakdown struct {
	ReservoirCount int     `json:"reservoir_count"`
	WaterActualHm3 float64 `json:"water_actual_hm3"`
	WaterTotalHm3  float64 `json:"water_total_hm3"`
	ReservePercent float64 `json:"reserve_percent"`
}

// NationalSummary aggregates current reserves across Spain (or a filtered basin).
type NationalSummary struct {
	Scope          string                  `json:"scope"`
	BasinID        int                     `json:"basin_id,omitempty"`
	BulletinDate   string                  `json:"bulletin_date"`
	BulletinYear   int                     `json:"bulletin_year"`
	BulletinWeek   int                     `json:"bulletin_week"`
	ReservoirCount int                     `json:"reservoir_count"`
	BasinCount     int                     `json:"basin_count"`
	WaterActualHm3 float64                 `json:"water_actual_hm3"`
	WaterTotalHm3  float64                 `json:"water_total_hm3"`
	ReservePercent float64                 `json:"reserve_percent"`
	WeeklyDeltaHm3 *float64                `json:"weekly_delta_hm3,omitempty"`
	WeeklyDeltaPct *float64                `json:"weekly_delta_pp,omitempty"`
	ByUse          map[string]UseBreakdown `json:"by_use,omitempty"`
	Source         string                  `json:"source"`
}

// ListOptions controls filtering and ordering of current reservoirs.
type ListOptions struct {
	Basin  string
	Use    string
	Search string
	Sort   string
	Limit  int
}

// HistoryOptions controls weekly historical series retrieval from Embalses_Total.
type HistoryOptions struct {
	Weeks int    // max latest weeks to return (default 52 when From/To are empty; 0 = all within From/To)
	From  string // optional YYYY-MM-DD inclusive lower bound
	To    string // optional YYYY-MM-DD inclusive upper bound
}

// HistoryPoint is one deduplicated weekly observation for a reservoir.
type HistoryPoint struct {
	Date           string   `json:"date"`
	BulletinYear   int      `json:"bulletin_year"`
	BulletinWeek   int      `json:"bulletin_week"`
	WaterActualHm3 float64  `json:"water_actual_hm3"`
	WaterTotalHm3  float64  `json:"water_total_hm3"`
	ReservePercent float64  `json:"reserve_percent"`
	WeeklyDeltaHm3 *float64 `json:"weekly_delta_hm3,omitempty"`
}

// ReservoirHistory wraps a reservoir's deduplicated weekly time series.
type ReservoirHistory struct {
	Reservoir        Reservoir      `json:"reservoir"`
	Count            int            `json:"count"`
	DuplicatesMerged int            `json:"duplicates_merged,omitempty"`
	Points           []HistoryPoint `json:"points"`
	Source           string         `json:"source"`
}

// YearPoint records a reservoir's reserve during the same bulletin week of a prior year.
type YearPoint struct {
	Year           int     `json:"year"`
	Date           string  `json:"date"`
	BulletinWeek   int     `json:"bulletin_week"`
	WaterActualHm3 float64 `json:"water_actual_hm3"`
	WaterTotalHm3  float64 `json:"water_total_hm3"`
	ReservePercent float64 `json:"reserve_percent"`
}

// YearComparison compares a reservoir's current bulletin week against the same week in prior years.
type YearComparison struct {
	Reservoir        Reservoir   `json:"reservoir"`
	BulletinWeek     int         `json:"bulletin_week"`
	YearsRequested   int         `json:"years_requested"`
	PriorYears       []YearPoint `json:"prior_years"`
	PrevYearDeltaHm3 *float64    `json:"prev_year_delta_hm3,omitempty"`
	PrevYearDeltaPct *float64    `json:"prev_year_delta_pp,omitempty"`
	MeanWaterHm3     *float64    `json:"mean_water_hm3,omitempty"`
	MeanReservePct   *float64    `json:"mean_reserve_percent,omitempty"`
	VsMeanDeltaHm3   *float64    `json:"vs_mean_delta_hm3,omitempty"`
	VsMeanDeltaPct   *float64    `json:"vs_mean_delta_pp,omitempty"`
	Source           string      `json:"source"`
}

// --- Raw ArcGIS REST payloads ---

type rawArcGISError struct {
	Code    int      `json:"code"`
	Message string   `json:"message"`
	Details []string `json:"details"`
}

type rawQueryResponse struct {
	Error                 *rawArcGISError `json:"error"`
	ExceededTransferLimit bool            `json:"exceededTransferLimit"`
	Features              []rawFeature    `json:"features"`
}

type rawFeature struct {
	Attributes rawAttributes `json:"attributes"`
	Geometry   *rawGeometry  `json:"geometry"`
}

type rawGeometry struct {
	X NullableFloat `json:"x"`
	Y NullableFloat `json:"y"`
}

type rawAttributes struct {
	EmbalseID         int           `json:"EMBALSE_ID"`
	EmbalseNombre     string        `json:"embalse_nombre"`
	AmbitoID          int           `json:"ambito_id"`
	AmbitoNombre      string        `json:"ambito_nombre"`
	AguaActual        NullableFloat `json:"agua_actual"`
	AguaTotal         NullableFloat `json:"agua_total"`
	PorcentajeReserva NullableFloat `json:"Porcentaje_Reserva"`
	VariacionReserva  NullableFloat `json:"Variacion_Reserva"`
	VariacionPorc     NullableFloat `json:"Variacion_Porcentaje"`
	Uso               string        `json:"Uso"`
	ElectricoFlag     int           `json:"electrico_flag"`
	EnergiaActual     NullableFloat `json:"energia_actual"`
	EnergiaTotal      NullableFloat `json:"energia_total"`
	PorcentajeEnergia NullableFloat `json:"Porcentaje_Energia"`
	Fecha             NullableInt64 `json:"fecha"`
	FechaStr          string        `json:"Fecha_str"`
	BoletinAnyo       int           `json:"boletin_anyo"`
	BoletinNum        int           `json:"boletin_num"`
}
