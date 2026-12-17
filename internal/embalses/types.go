package embalses

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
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

// NullableInt64 unmarshals an exact JSON integer (including exact integral decimals/exponents
// within int64 range) or null without fabricating 0 or losing precision via float64 (L04).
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
	v, err := ParseExactJSONInt64(trimmed)
	if err != nil {
		return err
	}
	n.Value = v
	n.Valid = true
	return nil
}

// ParseExactJSONInt64 parses a JSON number token strictly as an exact int64 without
// float64 rounding loss, underflow-to-zero, or overflow wrap (L04).
func ParseExactJSONInt64(trimmed []byte) (int64, error) {
	if len(trimmed) == 0 || len(trimmed) > 64 {
		return 0, fmt.Errorf("invalid integer token")
	}
	if trimmed[0] == '"' || trimmed[0] == '{' || trimmed[0] == '[' || trimmed[0] == 't' || trimmed[0] == 'f' || trimmed[0] == '+' {
		return 0, fmt.Errorf("expected JSON integer")
	}
	if !bytes.ContainsAny(trimmed, ".eE") {
		v, err := strconv.ParseInt(string(trimmed), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("integer out of range")
		}
		return v, nil
	}
	// Reject absurd exponents before big.Rat parsing to keep CPU/memory strictly bounded.
	s := string(trimmed)
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		exp, err := strconv.Atoi(s[idx+1:])
		if err != nil || exp < -30 || exp > 30 {
			return 0, fmt.Errorf("exponent out of bounds")
		}
	}
	rat, ok := new(big.Rat).SetString(s)
	if !ok {
		return 0, fmt.Errorf("invalid numeric token")
	}
	if !rat.IsInt() {
		return 0, fmt.Errorf("non-integral numeric value")
	}
	num := rat.Num()
	if !num.IsInt64() {
		return 0, fmt.Errorf("integer out of int64 range")
	}
	return num.Int64(), nil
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
// Stored energy fields (GWh) are emitted whenever the reservoir reports a positive energy
// capacity (energia_total > 0), regardless of whether Uso is Consuntivo or Hidroeléctrico (H02).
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

	// Unrounded raw values retained internally for accurate multi-year averaging (L05).
	rawWaterActual    float64
	rawWaterTotal     float64
	rawReservePercent float64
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

// NationalSummary aggregates current reserves across peninsular Spain (or a filtered basin).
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
	Weeks int    // max latest weeks to return (default 52; 0 = all within range)
	From  string // optional YYYY-MM-DD inclusive lower bound
	To    string // optional YYYY-MM-DD inclusive upper bound
}

// ReservoirRef identifies a reservoir for history queries, including historical-only IDs (M05).
type ReservoirRef struct {
	ID                int    `json:"id"`
	Name              string `json:"name,omitempty"`
	BasinID           int    `json:"basin_id,omitempty"`
	BasinName         string `json:"basin_name,omitempty"`
	InCurrentBulletin bool   `json:"in_current_bulletin"`
}

// HistoryPoint is one deduplicated weekly observation for a reservoir.
type HistoryPoint struct {
	Date                  string   `json:"date"`
	BulletinYear          int      `json:"bulletin_year"`
	BulletinWeek          int      `json:"bulletin_week"`
	WaterActualHm3        float64  `json:"water_actual_hm3"`
	WaterTotalHm3         float64  `json:"water_total_hm3"`
	ReservePercent        *float64 `json:"reserve_percent,omitempty"`
	ComputedPercent       *float64 `json:"computed_percent,omitempty"`
	WeeklyDeltaHm3        *float64 `json:"weekly_delta_hm3,omitempty"`
	InconsistentSourceRow bool     `json:"inconsistent_source_row,omitempty"`
	QualityNotes          []string `json:"quality_notes,omitempty"`

	// Unrounded raw values retained internally for exact equality & L05 averaging.
	rawActual float64
	rawTotal  float64
	rawPct    float64
	hasRawPct bool
	rawDelta  float64
	hasDelta  bool
}

// ReservoirHistory wraps a reservoir's deduplicated weekly time series.
type ReservoirHistory struct {
	Reservoir           ReservoirRef   `json:"reservoir"`
	Count               int            `json:"count"`
	DuplicatesMerged    int            `json:"duplicates_merged,omitempty"`
	DataQualityWarnings []string       `json:"data_quality_warnings,omitempty"`
	Points              []HistoryPoint `json:"points"`
	Source              string         `json:"source"`
}

// YearPoint records a reservoir's reserve during the same bulletin week of a prior year.
type YearPoint struct {
	Year                  int      `json:"year"`
	Date                  string   `json:"date"`
	BulletinWeek          int      `json:"bulletin_week"`
	WaterActualHm3        float64  `json:"water_actual_hm3"`
	WaterTotalHm3         float64  `json:"water_total_hm3"`
	ReservePercent        *float64 `json:"reserve_percent,omitempty"`
	ComputedPercent       *float64 `json:"computed_percent,omitempty"`
	InconsistentSourceRow bool     `json:"inconsistent_source_row,omitempty"`
	QualityNotes          []string `json:"quality_notes,omitempty"`

	rawActual float64
	rawPct    float64
}

// YearComparison compares a reservoir's current bulletin week against the same week in prior years.
// Source rows with contradictory volume/percentage ratios are excluded from derived means and
// surfaced explicitly in ExcludedYears and DataQualityWarnings (H03).
type YearComparison struct {
	Reservoir           Reservoir   `json:"reservoir"`
	BulletinWeek        int         `json:"bulletin_week"`
	YearsRequested      int         `json:"years_requested"`
	PriorYears          []YearPoint `json:"prior_years"`
	ExcludedYears       []YearPoint `json:"excluded_inconsistent_years,omitempty"`
	DataQualityWarnings []string    `json:"data_quality_warnings,omitempty"`
	PrevYearDeltaHm3    *float64    `json:"prev_year_delta_hm3,omitempty"`
	PrevYearDeltaPct    *float64    `json:"prev_year_delta_pp,omitempty"`
	MeanWaterHm3        *float64    `json:"mean_water_hm3,omitempty"`
	MeanReservePct      *float64    `json:"mean_reserve_percent,omitempty"`
	VsMeanDeltaHm3      *float64    `json:"vs_mean_delta_hm3,omitempty"`
	VsMeanDeltaPct      *float64    `json:"vs_mean_delta_pp,omitempty"`
	Source              string      `json:"source"`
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
	Features              *[]rawFeature   `json:"features"`
}

type rawLayerMetadata struct {
	Error          *rawArcGISError `json:"error"`
	ObjectIDField  string          `json:"objectIdField"`
	MaxRecordCount int             `json:"maxRecordCount"`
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
