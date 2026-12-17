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
	if epochMs.Valid && epochMs.Value > 0 {
		ts := time.UnixMilli(epochMs.Value).UTC()
		return ts, ts.Format("2006-01-02"), true
	}
	s := strings.TrimSpace(fechaStr)
	if len(s) == 8 {
		if ts, err := time.Parse("02012006", s); err == nil {
			u := ts.UTC()
			return u, u.Format("2006-01-02"), true
		}
	}
	return time.Time{}, "", false
}

func normalizeReservoir(feat rawFeature) (Reservoir, error) {
	a := feat.Attributes
	name := strings.TrimSpace(html.UnescapeString(a.EmbalseNombre))
	if a.EmbalseID <= 0 || name == "" {
		return Reservoir{}, &UpstreamError{Message: "malformed reservoir feature: missing EMBALSE_ID or embalse_nombre"}
	}
	if !a.AguaActual.Valid || !a.AguaTotal.Valid || a.AguaTotal.Value <= 0 || a.AguaActual.Value < 0 {
		return Reservoir{}, &UpstreamError{Message: fmt.Sprintf("malformed reservoir %d (%s): invalid agua_actual or agua_total", a.EmbalseID, name)}
	}
	actual, ok1 := safeRound(a.AguaActual.Value, 2)
	total, ok2 := safeRound(a.AguaTotal.Value, 2)
	if !ok1 || !ok2 {
		return Reservoir{}, &UpstreamError{Message: fmt.Sprintf("reservoir %d water volumes overflowed numeric range", a.EmbalseID)}
	}

	pct := (a.AguaActual.Value / a.AguaTotal.Value) * 100.0
	if a.PorcentajeReserva.Valid {
		pct = a.PorcentajeReserva.Value
	}
	pctRounded, ok3 := safeRound(pct, 2)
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
	var energyActual, energyTotal, energyPct *float64
	if hydro {
		var okE1, okE2, okE3 bool
		energyActual, okE1 = roundPtr(a.EnergiaActual, 2)
		if a.EnergiaTotal.Valid && a.EnergiaTotal.Value > 0 {
			energyTotal, okE2 = roundPtr(a.EnergiaTotal, 2)
		} else {
			okE2 = true
		}
		energyPct, okE3 = roundPtr(a.PorcentajeEnergia, 2)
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
		ID:              a.EmbalseID,
		Name:            name,
		BasinID:         a.AmbitoID,
		BasinName:       strings.TrimSpace(html.UnescapeString(a.AmbitoNombre)),
		Use:             strings.TrimSpace(a.Uso),
		Hydroelectric:   hydro,
		WaterActualHm3:  actual,
		WaterTotalHm3:   total,
		ReservePercent:  pctRounded,
		WeeklyDeltaHm3:  deltaHm3,
		WeeklyDeltaPct:  deltaPct,
		EnergyActualGWh: energyActual,
		EnergyTotalGWh:  energyTotal,
		EnergyPercent:   energyPct,
		Latitude:        lat,
		Longitude:       lon,
		BulletinDate:    dateStr,
		BulletinYear:    a.BoletinAnyo,
		BulletinWeek:    a.BoletinNum,
	}, nil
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

func buildBasinSummaries(all []Reservoir) []BasinSummary {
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
		a.actual += r.WaterActualHm3
		a.total += r.WaterTotalHm3
		if r.WeeklyDeltaHm3 != nil {
			a.delta += *r.WeeklyDeltaHm3
		} else {
			a.hasAllDelt = false
		}
		if r.BulletinDate > a.date {
			a.date = r.BulletinDate
		}
	}
	out := make([]BasinSummary, 0, len(byID))
	for _, a := range byID {
		actual, _ := safeRound(a.actual, 2)
		total, _ := safeRound(a.total, 2)
		pct := 0.0
		if a.total > 0 {
			pct, _ = safeRound((a.actual/a.total)*100.0, 2)
		}
		var dHm3, dPct *float64
		if a.hasAllDelt {
			v, _ := safeRound(a.delta, 2)
			dHm3 = &v
			if a.total > 0 {
				dp, _ := safeRound((a.delta/a.total)*100.0, 2)
				dPct = &dp
			}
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
	return out
}

func buildNationalSummary(scope string, basinID int, rows []Reservoir) *NationalSummary {
	var totalActual, totalCap, totalDelta float64
	hasAllDelta := len(rows) > 0
	basins := map[int]struct{}{}
	byUseAcc := map[string]*UseBreakdown{}
	var latestDate string
	var latestYear, latestWeek int

	for _, r := range rows {
		basins[r.BasinID] = struct{}{}
		totalActual += r.WaterActualHm3
		totalCap += r.WaterTotalHm3
		if r.WeeklyDeltaHm3 != nil {
			totalDelta += *r.WeeklyDeltaHm3
		} else {
			hasAllDelta = false
		}
		if r.BulletinDate > latestDate {
			latestDate = r.BulletinDate
			latestYear = r.BulletinYear
			latestWeek = r.BulletinWeek
		}
		useKey := r.Use
		if useKey == "" {
			useKey = "Unknown"
		}
		ub, ok := byUseAcc[useKey]
		if !ok {
			ub = &UseBreakdown{}
			byUseAcc[useKey] = ub
		}
		ub.ReservoirCount++
		ub.WaterActualHm3 += r.WaterActualHm3
		ub.WaterTotalHm3 += r.WaterTotalHm3
	}

	byUse := make(map[string]UseBreakdown, len(byUseAcc))
	for k, ub := range byUseAcc {
		act, _ := safeRound(ub.WaterActualHm3, 2)
		capHm3, _ := safeRound(ub.WaterTotalHm3, 2)
		pct := 0.0
		if ub.WaterTotalHm3 > 0 {
			pct, _ = safeRound((ub.WaterActualHm3/ub.WaterTotalHm3)*100.0, 2)
		}
		byUse[k] = UseBreakdown{
			ReservoirCount: ub.ReservoirCount,
			WaterActualHm3: act,
			WaterTotalHm3:  capHm3,
			ReservePercent: pct,
		}
	}

	act, _ := safeRound(totalActual, 2)
	capHm3, _ := safeRound(totalCap, 2)
	pct := 0.0
	if totalCap > 0 {
		pct, _ = safeRound((totalActual/totalCap)*100.0, 2)
	}
	var dHm3, dPct *float64
	if hasAllDelta {
		v, _ := safeRound(totalDelta, 2)
		dHm3 = &v
		if totalCap > 0 {
			dp, _ := safeRound((totalDelta/totalCap)*100.0, 2)
			dPct = &dp
		}
	}

	return &NationalSummary{
		Scope:          scope,
		BasinID:        basinID,
		BulletinDate:   latestDate,
		BulletinYear:   latestYear,
		BulletinWeek:   latestWeek,
		ReservoirCount: len(rows),
		BasinCount:     len(basins),
		WaterActualHm3: act,
		WaterTotalHm3:  capHm3,
		ReservePercent: pct,
		WeeklyDeltaHm3: dHm3,
		WeeklyDeltaPct: dPct,
		ByUse:          byUse,
		Source:         sourceMITECO,
	}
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

func normalizeHistoryFeatures(res Reservoir, features []rawFeature, opts HistoryOptions) (*ReservoirHistory, error) {
	type timedPoint struct {
		at    time.Time
		point HistoryPoint
	}
	byEpoch := make(map[int64]timedPoint, len(features))
	duplicatesMerged := 0

	for _, feat := range features {
		a := feat.Attributes
		ts, dateStr, okDate := parseBulletinDateUTC(a.Fecha, a.FechaStr)
		if !okDate {
			continue
		}
		if !a.AguaActual.Valid || !a.AguaTotal.Valid || a.AguaTotal.Value <= 0 || a.AguaActual.Value < 0 {
			continue
		}
		actual, ok1 := safeRound(a.AguaActual.Value, 2)
		total, ok2 := safeRound(a.AguaTotal.Value, 2)
		if !ok1 || !ok2 {
			return nil, &UpstreamError{Message: fmt.Sprintf("history reading for reservoir %d overflowed numeric range", res.ID)}
		}
		pct := (a.AguaActual.Value / a.AguaTotal.Value) * 100.0
		if a.PorcentajeReserva.Valid {
			pct = a.PorcentajeReserva.Value
		}
		pctRounded, ok3 := safeRound(pct, 2)
		if !ok3 {
			return nil, &UpstreamError{Message: fmt.Sprintf("history percentage for reservoir %d overflowed", res.ID)}
		}
		delta, ok4 := roundPtr(a.VariacionReserva, 2)
		if !ok4 {
			return nil, &UpstreamError{Message: fmt.Sprintf("history delta for reservoir %d overflowed", res.ID)}
		}

		epochDay := ts.Unix()
		pt := HistoryPoint{
			Date:           dateStr,
			BulletinYear:   a.BoletinAnyo,
			BulletinWeek:   a.BoletinNum,
			WaterActualHm3: actual,
			WaterTotalHm3:  total,
			ReservePercent: pctRounded,
			WeeklyDeltaHm3: delta,
		}
		if prev, dup := byEpoch[epochDay]; dup {
			if math.Abs(prev.point.WaterActualHm3-pt.WaterActualHm3) > 0.05 ||
				math.Abs(prev.point.WaterTotalHm3-pt.WaterTotalHm3) > 0.05 {
				return nil, &UpstreamError{
					Message: fmt.Sprintf("conflicting duplicate history rows for reservoir %d on %s (%.2f vs %.2f hm3)", res.ID, dateStr, prev.point.WaterActualHm3, pt.WaterActualHm3),
				}
			}
			duplicatesMerged++
			continue
		}
		byEpoch[epochDay] = timedPoint{at: ts, point: pt}
	}

	var fromTime, toTime time.Time
	if opts.From != "" {
		t, err := time.Parse("2006-01-02", opts.From)
		if err != nil {
			return nil, &ValidationError{Message: fmt.Sprintf("invalid from date %q (expected YYYY-MM-DD)", opts.From)}
		}
		fromTime = t.UTC()
	}
	if opts.To != "" {
		t, err := time.Parse("2006-01-02", opts.To)
		if err != nil {
			return nil, &ValidationError{Message: fmt.Sprintf("invalid to date %q (expected YYYY-MM-DD)", opts.To)}
		}
		toTime = t.UTC().Add(24*time.Hour - time.Nanosecond)
	}
	if !fromTime.IsZero() && !toTime.IsZero() && fromTime.After(toTime) {
		return nil, &ValidationError{Message: "from date must be <= to date"}
	}

	ordered := make([]timedPoint, 0, len(byEpoch))
	for _, tp := range byEpoch {
		if !fromTime.IsZero() && tp.at.Before(fromTime) {
			continue
		}
		if !toTime.IsZero() && tp.at.After(toTime) {
			continue
		}
		ordered = append(ordered, tp)
	}
	// Sort strictly chronologically by UTC instant before slicing latest N weeks.
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].at.Before(ordered[j].at) })

	if opts.Weeks > 0 && len(ordered) > opts.Weeks {
		ordered = ordered[len(ordered)-opts.Weeks:]
	}
	if len(ordered) == 0 {
		return nil, &NotFoundError{Message: fmt.Sprintf("no historical records found for reservoir %d (%s) matching the requested range", res.ID, res.Name)}
	}

	points := make([]HistoryPoint, len(ordered))
	for i, tp := range ordered {
		points[i] = tp.point
	}
	return &ReservoirHistory{
		Reservoir:        cloneReservoir(res),
		Count:            len(points),
		DuplicatesMerged: duplicatesMerged,
		Points:           points,
		Source:           sourceMITECO,
	}, nil
}
