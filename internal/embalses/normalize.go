package embalses

import (
	"fmt"
	"html"
	"math"
	"sort"
	"strings"
	"time"
	_ "time/tzdata"
)

const (
	minValidBulletinYear = 1900
	maxValidBulletinYear = 2200
	ratioMismatchTolPP   = 0.5 // flag source rows whose Porcentaje_Reserva disagrees with agua_actual/agua_total by >0.5 pp (H03)
)

// FoldText lowercases and strips both precomposed Spanish/Latin diacritics and
// Unicode combining diacritical marks (NFD) for accent-insensitive matching.
func FoldText(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= 0x0300 && r <= 0x036F {
			continue
		}
		switch r {
		case 'á', 'à', 'ä', 'â', 'ã':
			b.WriteByte('a')
		case 'é', 'è', 'ë', 'ê':
			b.WriteByte('e')
		case 'í', 'ì', 'ï', 'î':
			b.WriteByte('i')
		case 'ó', 'ò', 'ö', 'ô', 'õ':
			b.WriteByte('o')
		case 'ú', 'ù', 'ü', 'û':
			b.WriteByte('u')
		case 'ñ':
			b.WriteByte('n')
		case 'ç':
			b.WriteByte('c')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizeUse validates and normalizes a reservoir use filter.
func NormalizeUse(raw string) (string, error) {
	switch FoldText(raw) {
	case "":
		return "", nil
	case "consuntivo", "consumptive":
		return "Consuntivo", nil
	case "hidroelectrico", "hydroelectric", "hydro":
		return "Hidroeléctrico", nil
	default:
		return "", &ValidationError{Message: fmt.Sprintf("invalid use %q (valid: consuntivo, hidroelectrico)", raw)}
	}
}

// ValidSortOrders lists the supported reservoir sort modes.
var ValidSortOrders = []string{
	"percent-asc",
	"percent-desc",
	"water-desc",
	"capacity-desc",
	"delta-asc",
	"delta-desc",
	"name",
}

// NormalizeSort validates and normalizes a reservoir sort order.
func NormalizeSort(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "percent-asc", nil
	}
	for _, valid := range ValidSortOrders {
		if s == valid {
			return valid, nil
		}
	}
	return "", &ValidationError{Message: fmt.Sprintf("invalid sort %q (valid: %s)", raw, strings.Join(ValidSortOrders, ", "))}
}

// ValidateDateRange parses and validates optional YYYY-MM-DD from/to bounds before I/O (M06).
func ValidateDateRange(fromStr, toStr string) (time.Time, time.Time, error) {
	var fromT, toT time.Time
	if fromStr != "" {
		t, err := time.Parse("2006-01-02", fromStr)
		if err != nil {
			return time.Time{}, time.Time{}, &ValidationError{Message: fmt.Sprintf("invalid from date %q (expected YYYY-MM-DD)", fromStr)}
		}
		fromT = t.UTC()
	}
	if toStr != "" {
		t, err := time.Parse("2006-01-02", toStr)
		if err != nil {
			return time.Time{}, time.Time{}, &ValidationError{Message: fmt.Sprintf("invalid to date %q (expected YYYY-MM-DD)", toStr)}
		}
		toT = t.UTC()
	}
	if !fromT.IsZero() && !toT.IsZero() && fromT.After(toT) {
		return time.Time{}, time.Time{}, &ValidationError{Message: "from date must be <= to date"}
	}
	return fromT, toT, nil
}

func safeRound(val float64, decimals int) (float64, bool) {
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, false
	}
	pow := math.Pow(10, float64(decimals))
	scaled := val * pow
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) {
		return 0, false
	}
	out := math.Round(scaled) / pow
	if math.IsNaN(out) || math.IsInf(out, 0) {
		return 0, false
	}
	return out, true
}

func roundPtr(nf NullableFloat, decimals int) (*float64, bool) {
	if !nf.Valid {
		return nil, true
	}
	v, ok := safeRound(nf.Value, decimals)
	if !ok {
		return nil, false
	}
	return &v, true
}

func parseBulletinDateUTC(epochMs NullableInt64, fechaStr string) (time.Time, string, bool) {
	if epochMs.Valid {
		// Reject impossible epoch dates (L04) before falling back to text.
		ts := time.UnixMilli(epochMs.Value).UTC()
		if y := ts.Year(); y >= minValidBulletinYear && y <= maxValidBulletinYear {
			dayStart := time.Date(ts.Year(), ts.Month(), ts.Day(), 0, 0, 0, 0, time.UTC)
			return dayStart, dayStart.Format("2006-01-02"), true
		}
		return time.Time{}, "", false
	}
	s := strings.TrimSpace(fechaStr)
	for _, layout := range []string{"02012006", "02/01/2006", "2006-01-02"} {
		if ts, err := time.Parse(layout, s); err == nil {
			if y := ts.Year(); y >= minValidBulletinYear && y <= maxValidBulletinYear {
				u := ts.UTC()
				return u, u.Format("2006-01-02"), true
			}
		}
	}
	return time.Time{}, "", false
}

func normalizeReservoir(feat rawFeature) (Reservoir, error) {
	a := feat.Attributes
	name := strings.TrimSpace(html.UnescapeString(a.EmbalseNombre))
	basinName := strings.TrimSpace(html.UnescapeString(a.AmbitoNombre))
	if a.EmbalseID <= 0 || name == "" {
		return Reservoir{}, &UpstreamError{Message: "malformed reservoir feature: missing EMBALSE_ID or embalse_nombre"}
	}
	if a.AmbitoID <= 0 || basinName == "" {
		return Reservoir{}, &UpstreamError{Message: fmt.Sprintf("malformed reservoir %d (%s): missing basin metadata", a.EmbalseID, name)}
	}
	if !a.AguaActual.Valid || !a.AguaTotal.Valid || a.AguaTotal.Value <= 0 || a.AguaActual.Value < 0 {
		return Reservoir{}, &UpstreamError{Message: fmt.Sprintf("malformed reservoir %d (%s): invalid agua_actual or agua_total", a.EmbalseID, name)}
	}
	actual, ok1 := safeRound(a.AguaActual.Value, 2)
	total, ok2 := safeRound(a.AguaTotal.Value, 2)
	if !ok1 || !ok2 || total <= 0 {
		return Reservoir{}, &UpstreamError{Message: fmt.Sprintf("reservoir %d water volumes out of representable range", a.EmbalseID)}
	}

	rawPct := (a.AguaActual.Value / a.AguaTotal.Value) * 100.0
	if a.PorcentajeReserva.Valid {
		rawPct = a.PorcentajeReserva.Value
	}
	pctRounded, ok3 := safeRound(rawPct, 2)
	if !ok3 {
		return Reservoir{}, &UpstreamError{Message: fmt.Sprintf("reservoir %d reserve percentage overflowed", a.EmbalseID)}
	}

	_, dateStr, okDate := parseBulletinDateUTC(a.Fecha, a.FechaStr)
	if !okDate {
		return Reservoir{}, &UpstreamError{Message: fmt.Sprintf("reservoir %d missing valid bulletin date", a.EmbalseID)}
	}

	deltaHm3, ok4 := roundPtr(a.VariacionReserva, 2)
	deltaPct, ok5 := roundPtr(a.VariacionPorc, 2)
	if !ok4 || !ok5 {
		return Reservoir{}, &UpstreamError{Message: fmt.Sprintf("reservoir %d weekly delta overflowed", a.EmbalseID)}
	}

	hydro := a.ElectricoFlag == 1 || strings.EqualFold(FoldText(a.Uso), "hidroelectrico")

	// H02: Emit stored energy (GWh) whenever positive energy capacity exists (covers both
	// Hidroeléctrico and the 113 Consuntivo reservoirs with stored hydroelectric energy),
	// retaining genuine 0 GWh actuals while omitting null readings and 0-capacity sentinels.
	var energyActual, energyTotal, energyPct *float64
	if a.EnergiaTotal.Valid && a.EnergiaTotal.Value > 0 {
		var okE1, okE2, okE3 bool
		energyTotal, okE2 = roundPtr(a.EnergiaTotal, 2)
		if a.EnergiaActual.Valid && a.EnergiaActual.Value >= 0 {
			energyActual, okE1 = roundPtr(a.EnergiaActual, 2)
		} else {
			okE1 = true
		}
		if a.PorcentajeEnergia.Valid {
			energyPct, okE3 = roundPtr(a.PorcentajeEnergia, 2)
		} else {
			okE3 = true
		}
		if !okE1 || !okE2 || !okE3 {
			return Reservoir{}, &UpstreamError{Message: fmt.Sprintf("reservoir %d energy reading overflowed", a.EmbalseID)}
		}
	}

	var lat, lon *float64
	if feat.Geometry != nil && feat.Geometry.Y.Valid && feat.Geometry.X.Valid {
		y, x := feat.Geometry.Y.Value, feat.Geometry.X.Value
		if y >= -90 && y <= 90 && x >= -180 && x <= 180 {
			yr, okY := safeRound(y, 6)
			xr, okX := safeRound(x, 6)
			if okY && okX {
				lat = &yr
				lon = &xr
			}
		}
	}

	return Reservoir{
		ID:                a.EmbalseID,
		Name:              name,
		BasinID:           a.AmbitoID,
		BasinName:         basinName,
		Use:               strings.TrimSpace(a.Uso),
		Hydroelectric:     hydro,
		WaterActualHm3:    actual,
		WaterTotalHm3:     total,
		ReservePercent:    pctRounded,
		WeeklyDeltaHm3:    deltaHm3,
		WeeklyDeltaPct:    deltaPct,
		EnergyActualGWh:   energyActual,
		EnergyTotalGWh:    energyTotal,
		EnergyPercent:     energyPct,
		Latitude:          lat,
		Longitude:         lon,
		BulletinDate:      dateStr,
		BulletinYear:      a.BoletinAnyo,
		BulletinWeek:      a.BoletinNum,
		rawWaterActual:    a.AguaActual.Value,
		rawWaterTotal:     a.AguaTotal.Value,
		rawReservePercent: rawPct,
	}, nil
}

func reservoirEquivalent(a, b Reservoir) bool {
	return a.ID == b.ID &&
		a.BasinID == b.BasinID &&
		a.BulletinDate == b.BulletinDate &&
		a.rawWaterActual == b.rawWaterActual &&
		a.rawWaterTotal == b.rawWaterTotal &&
		a.rawReservePercent == b.rawReservePercent
}

func cloneReservoir(r Reservoir) Reservoir {
	copyPtr := func(p *float64) *float64 {
		if p == nil {
			return nil
		}
		v := *p
		return &v
	}
	r.WeeklyDeltaHm3 = copyPtr(r.WeeklyDeltaHm3)
	r.WeeklyDeltaPct = copyPtr(r.WeeklyDeltaPct)
	r.EnergyActualGWh = copyPtr(r.EnergyActualGWh)
	r.EnergyTotalGWh = copyPtr(r.EnergyTotalGWh)
	r.EnergyPercent = copyPtr(r.EnergyPercent)
	r.Latitude = copyPtr(r.Latitude)
	r.Longitude = copyPtr(r.Longitude)
	return r
}

func buildBasinSummaries(all []Reservoir) ([]BasinSummary, error) {
	type acc struct {
		id         int
		name       string
		count      int
		actual     float64
		total      float64
		delta      float64
		hasAllDelt bool
		date       string
	}
	byID := map[int]*acc{}
	for _, r := range all {
		a, ok := byID[r.BasinID]
		if !ok {
			a = &acc{id: r.BasinID, name: r.BasinName, hasAllDelt: true, date: r.BulletinDate}
			byID[r.BasinID] = a
		}
		a.count++
		a.actual += r.rawWaterActual
		a.total += r.rawWaterTotal
		if r.WeeklyDeltaHm3 != nil {
			a.delta += *r.WeeklyDeltaHm3
		} else {
			a.hasAllDelt = false
		}
	}
	out := make([]BasinSummary, 0, len(byID))
	for _, a := range byID {
		actual, ok1 := safeRound(a.actual, 2)
		total, ok2 := safeRound(a.total, 2)
		if !ok1 || !ok2 || total <= 0 {
			return nil, &UpstreamError{Message: fmt.Sprintf("basin %d (%s) aggregate water overflowed", a.id, a.name)}
		}
		pct, ok3 := safeRound((a.actual/a.total)*100.0, 2)
		if !ok3 {
			return nil, &UpstreamError{Message: fmt.Sprintf("basin %d (%s) reserve percentage overflowed", a.id, a.name)}
		}
		var dHm3, dPct *float64
		if a.hasAllDelt {
			v, ok4 := safeRound(a.delta, 2)
			dp, ok5 := safeRound((a.delta/a.total)*100.0, 2)
			if !ok4 || !ok5 {
				return nil, &UpstreamError{Message: fmt.Sprintf("basin %d (%s) delta overflowed", a.id, a.name)}
			}
			dHm3 = &v
			dPct = &dp
		}
		out = append(out, BasinSummary{
			ID:             a.id,
			Name:           a.name,
			ReservoirCount: a.count,
			WaterActualHm3: actual,
			WaterTotalHm3:  total,
			ReservePercent: pct,
			WeeklyDeltaHm3: dHm3,
			WeeklyDeltaPct: dPct,
			BulletinDate:   a.date,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ReservePercent != out[j].ReservePercent {
			return out[i].ReservePercent < out[j].ReservePercent
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func buildNationalSummary(scope string, basinID int, rows []Reservoir) (*NationalSummary, error) {
	if len(rows) == 0 {
		return nil, &UpstreamError{Message: "cannot build summary from zero reservoirs"}
	}
	var totalActual, totalCap, totalDelta float64
	hasAllDelta := true
	basins := map[int]struct{}{}
	byUseAcc := map[string]*struct {
		count  int
		actual float64
		total  float64
	}{}
	bulletinDate := rows[0].BulletinDate
	bulletinYear := rows[0].BulletinYear
	bulletinWeek := rows[0].BulletinWeek

	for _, r := range rows {
		basins[r.BasinID] = struct{}{}
		totalActual += r.rawWaterActual
		totalCap += r.rawWaterTotal
		if r.WeeklyDeltaHm3 != nil {
			totalDelta += *r.WeeklyDeltaHm3
		} else {
			hasAllDelta = false
		}
		useKey := r.Use
		if useKey == "" {
			useKey = "Unknown"
		}
		ub, ok := byUseAcc[useKey]
		if !ok {
			ub = &struct {
				count  int
				actual float64
				total  float64
			}{}
			byUseAcc[useKey] = ub
		}
		ub.count++
		ub.actual += r.rawWaterActual
		ub.total += r.rawWaterTotal
	}

	byUse := make(map[string]UseBreakdown, len(byUseAcc))
	for k, ub := range byUseAcc {
		act, ok1 := safeRound(ub.actual, 2)
		capHm3, ok2 := safeRound(ub.total, 2)
		if !ok1 || !ok2 || capHm3 <= 0 {
			return nil, &UpstreamError{Message: fmt.Sprintf("use breakdown %q aggregate overflowed", k)}
		}
		pct, ok3 := safeRound((ub.actual/ub.total)*100.0, 2)
		if !ok3 {
			return nil, &UpstreamError{Message: fmt.Sprintf("use breakdown %q percentage overflowed", k)}
		}
		byUse[k] = UseBreakdown{
			ReservoirCount: ub.count,
			WaterActualHm3: act,
			WaterTotalHm3:  capHm3,
			ReservePercent: pct,
		}
	}

	act, ok1 := safeRound(totalActual, 2)
	capHm3, ok2 := safeRound(totalCap, 2)
	if !ok1 || !ok2 || capHm3 <= 0 {
		return nil, &UpstreamError{Message: "summary aggregate water volumes overflowed"}
	}
	pct, ok3 := safeRound((totalActual/totalCap)*100.0, 2)
	if !ok3 {
		return nil, &UpstreamError{Message: "summary reserve percentage overflowed"}
	}
	var dHm3, dPct *float64
	if hasAllDelta {
		v, ok4 := safeRound(totalDelta, 2)
		dp, ok5 := safeRound((totalDelta/totalCap)*100.0, 2)
		if !ok4 || !ok5 {
			return nil, &UpstreamError{Message: "summary weekly delta overflowed"}
		}
		dHm3 = &v
		dPct = &dp
	}

	return &NationalSummary{
		Scope:          scope,
		BasinID:        basinID,
		BulletinDate:   bulletinDate,
		BulletinYear:   bulletinYear,
		BulletinWeek:   bulletinWeek,
		ReservoirCount: len(rows),
		BasinCount:     len(basins),
		WaterActualHm3: act,
		WaterTotalHm3:  capHm3,
		ReservePercent: pct,
		WeeklyDeltaHm3: dHm3,
		WeeklyDeltaPct: dPct,
		ByUse:          byUse,
		Source:         sourceMITECO,
	}, nil
}

func containsToken(text, query string) bool {
	tokens := strings.FieldsFunc(text, func(r rune) bool {
		return r == ' ' || r == '/' || r == '-' || r == '(' || r == ')' || r == ',' || r == '.'
	})
	for _, tok := range tokens {
		if tok == query || strings.HasPrefix(tok, query) {
			return true
		}
	}
	return false
}

// normalizeHistoryFeatures validates reservoir IDs (M04), enforces calendar/window scope BEFORE
// duplicate conflict checks (M01), preserves zero-capacity observations with quality notes (M03),
// and flags volume/percentage/delta contradictions (H03) without silently rewriting source values.
func normalizeHistoryFeatures(ref ReservoirRef, features []rawFeature, opts HistoryOptions, fromTime, toTime time.Time) (*ReservoirHistory, error) {
	type rawGrouped struct {
		date time.Time
		rows []rawFeature
	}
	groups := make(map[string]*rawGrouped, len(features))

	for i, feat := range features {
		a := feat.Attributes
		// M04: Never silently accept rows belonging to a different reservoir ID.
		if a.EmbalseID != ref.ID {
			return nil, &UpstreamError{
				Message: fmt.Sprintf("history response row %d returned EMBALSE_ID=%d, expected %d", i, a.EmbalseID, ref.ID),
			}
		}
		ts, dateStr, okDate := parseBulletinDateUTC(a.Fecha, a.FechaStr)
		if !okDate {
			return nil, &UpstreamError{
				Message: fmt.Sprintf("history response row %d for reservoir %d missing valid bulletin date", i, ref.ID),
			}
		}
		if !fromTime.IsZero() && ts.Before(fromTime) {
			continue
		}
		if !toTime.IsZero() && ts.After(toTime) {
			continue
		}
		g, ok := groups[dateStr]
		if !ok {
			g = &rawGrouped{date: ts}
			groups[dateStr] = g
		}
		g.rows = append(g.rows, feat)
	}

	if len(groups) == 0 {
		return nil, &NotFoundError{Message: fmt.Sprintf("no historical records found for reservoir %d matching the requested range", ref.ID)}
	}

	// Sort unique in-range UTC dates chronologically, then slice latest N weeks BEFORE merging (M01).
	dates := make([]string, 0, len(groups))
	for d := range groups {
		dates = append(dates, d)
	}
	sort.Strings(dates)
	if opts.Weeks > 0 && len(dates) > opts.Weeks {
		dates = dates[len(dates)-opts.Weeks:]
	}

	points := make([]HistoryPoint, 0, len(dates))
	duplicatesMerged := 0
	var warnings []string
	inconsistentCount := 0
	zeroCapCount := 0

	for _, dateStr := range dates {
		g := groups[dateStr]
		var chosen *HistoryPoint
		for _, feat := range g.rows {
			a := feat.Attributes
			if ref.Name == "" && strings.TrimSpace(a.EmbalseNombre) != "" {
				ref.Name = strings.TrimSpace(html.UnescapeString(a.EmbalseNombre))
			}
			if ref.BasinID == 0 && a.AmbitoID > 0 {
				ref.BasinID = a.AmbitoID
			}
			if ref.BasinName == "" && strings.TrimSpace(a.AmbitoNombre) != "" {
				ref.BasinName = strings.TrimSpace(html.UnescapeString(a.AmbitoNombre))
			}

			if !a.AguaActual.Valid || !a.AguaTotal.Valid || a.AguaActual.Value < 0 || a.AguaTotal.Value < 0 {
				return nil, &UpstreamError{
					Message: fmt.Sprintf("malformed historical water volume for reservoir %d on %s", ref.ID, dateStr),
				}
			}
			actual, ok1 := safeRound(a.AguaActual.Value, 2)
			total, ok2 := safeRound(a.AguaTotal.Value, 2)
			if !ok1 || !ok2 {
				return nil, &UpstreamError{Message: fmt.Sprintf("history reading for reservoir %d on %s overflowed", ref.ID, dateStr)}
			}
			delta, okD := roundPtr(a.VariacionReserva, 2)
			if !okD {
				return nil, &UpstreamError{Message: fmt.Sprintf("history delta for reservoir %d on %s overflowed", ref.ID, dateStr)}
			}

			pt := HistoryPoint{
				Date:           dateStr,
				BulletinYear:   a.BoletinAnyo,
				BulletinWeek:   a.BoletinNum,
				WaterActualHm3: actual,
				WaterTotalHm3:  total,
				WeeklyDeltaHm3: delta,
				rawActual:      a.AguaActual.Value,
				rawTotal:       a.AguaTotal.Value,
				hasDelta:       a.VariacionReserva.Valid,
			}
			if a.VariacionReserva.Valid {
				pt.rawDelta = a.VariacionReserva.Value
			}

			if a.AguaTotal.Value == 0 {
				// M03: Preserve valid water observation with zero-capacity denominator flagged explicitly.
				pt.InconsistentSourceRow = true
				pt.QualityNotes = append(pt.QualityNotes, "zero_capacity_denominator")
				if a.PorcentajeReserva.Valid {
					p, ok := safeRound(a.PorcentajeReserva.Value, 2)
					if ok {
						pt.ReservePercent = &p
						pt.rawPct = a.PorcentajeReserva.Value
						pt.hasRawPct = true
					}
				}
			} else {
				computedRaw := (a.AguaActual.Value / a.AguaTotal.Value) * 100.0
				computed, okC := safeRound(computedRaw, 2)
				if !okC {
					return nil, &UpstreamError{Message: fmt.Sprintf("computed percentage overflow for reservoir %d on %s", ref.ID, dateStr)}
				}
				pt.ComputedPercent = &computed
				if a.PorcentajeReserva.Valid {
					reported, okR := safeRound(a.PorcentajeReserva.Value, 2)
					if !okR {
						return nil, &UpstreamError{Message: fmt.Sprintf("reported percentage overflow for reservoir %d on %s", ref.ID, dateStr)}
					}
					pt.ReservePercent = &reported
					pt.rawPct = a.PorcentajeReserva.Value
					pt.hasRawPct = true
					// H03: Detect contradictory upstream percentage vs same-row volume ratio.
					if math.Abs(a.PorcentajeReserva.Value-computedRaw) > ratioMismatchTolPP {
						pt.InconsistentSourceRow = true
						pt.QualityNotes = append(pt.QualityNotes, fmt.Sprintf("source_percent_differs_from_volume_ratio(reported=%.2f%%,computed=%.2f%%)", reported, computed))
					}
				} else {
					pt.ReservePercent = &computed
					pt.rawPct = computedRaw
					pt.hasRawPct = true
				}
			}

			if chosen == nil {
				copied := pt
				chosen = &copied
				continue
			}

			// M01: Exact raw comparison across all observation fields; report exact conflicting field.
			if err := checkExactDuplicate(ref.ID, dateStr, *chosen, pt); err != nil {
				return nil, err
			}
			duplicatesMerged++
		}

		if chosen.WaterTotalHm3 == 0 {
			zeroCapCount++
		} else if chosen.InconsistentSourceRow {
			inconsistentCount++
		}
		points = append(points, *chosen)
	}

	// H03: Check weekly delta consistency across consecutive 7-day bulletins.
	deltaMismatchCount := 0
	for i := 1; i < len(points); i++ {
		prev, cur := &points[i-1], &points[i]
		tPrev, err1 := time.Parse("2006-01-02", prev.Date)
		tCur, err2 := time.Parse("2006-01-02", cur.Date)
		if err1 == nil && err2 == nil && tCur.Sub(tPrev) == 7*24*time.Hour && cur.hasDelta {
			observedDelta := cur.rawActual - prev.rawActual
			if math.Abs(cur.rawDelta-observedDelta) > 0.5 {
				cur.InconsistentSourceRow = true
				cur.QualityNotes = append(cur.QualityNotes, fmt.Sprintf("source_weekly_delta_differs_from_consecutive_volumes(reported=%+.2f,observed=%+.2f)", cur.rawDelta, observedDelta))
				deltaMismatchCount++
			}
		}
	}

	if inconsistentCount > 0 {
		warnings = append(warnings, fmt.Sprintf("%d weekly observation(s) have inconsistent MITECO source fields (volume/percentage ratio mismatch)", inconsistentCount))
	}
	if deltaMismatchCount > 0 {
		warnings = append(warnings, fmt.Sprintf("%d weekly observation(s) have source weekly_delta_hm3 disagreeing with consecutive water volumes", deltaMismatchCount))
	}
	if zeroCapCount > 0 {
		warnings = append(warnings, fmt.Sprintf("%d observation(s) report zero capacity denominator (reserve_percent omitted)", zeroCapCount))
	}

	return &ReservoirHistory{
		Reservoir:           ref,
		Count:               len(points),
		DuplicatesMerged:    duplicatesMerged,
		DataQualityWarnings: warnings,
		Points:              points,
		Source:              sourceMITECO,
	}, nil
}

func checkExactDuplicate(reservoirID int, dateStr string, a, b HistoryPoint) error {
	if a.rawActual != b.rawActual {
		return &UpstreamError{Message: fmt.Sprintf("conflicting duplicate history rows for reservoir %d on %s: agua_actual %.4g vs %.4g hm3", reservoirID, dateStr, a.rawActual, b.rawActual)}
	}
	if a.rawTotal != b.rawTotal {
		return &UpstreamError{Message: fmt.Sprintf("conflicting duplicate history rows for reservoir %d on %s: agua_total %.4g vs %.4g hm3", reservoirID, dateStr, a.rawTotal, b.rawTotal)}
	}
	if a.hasRawPct != b.hasRawPct || a.rawPct != b.rawPct {
		return &UpstreamError{Message: fmt.Sprintf("conflicting duplicate history rows for reservoir %d on %s: Porcentaje_Reserva %.4g vs %.4g", reservoirID, dateStr, a.rawPct, b.rawPct)}
	}
	if a.hasDelta != b.hasDelta || a.rawDelta != b.rawDelta {
		return &UpstreamError{Message: fmt.Sprintf("conflicting duplicate history rows for reservoir %d on %s: Variacion_Reserva %.4g vs %.4g", reservoirID, dateStr, a.rawDelta, b.rawDelta)}
	}
	return nil
}
