package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"github.com/AbrahamCete/embalses-cli/internal/embalses"
)

var (
	ansiCSIRegex = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	ansiOSCRegex = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	ansiEscRegex = regexp.MustCompile(`\x1b[@-_]`)
)

// sanitizeText removes ANSI escape sequences, ASCII/C1 controls, Unicode BiDi
// overrides/isolates, and flattens Unicode line/paragraph separators.
func sanitizeText(s string) string {
	s = ansiOSCRegex.ReplaceAllString(s, "")
	s = ansiCSIRegex.ReplaceAllString(s, "")
	s = ansiEscRegex.ReplaceAllString(s, "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == '\u2028' || r == '\u2029':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			continue
		case r == '\u061C' || r == '\u200E' || r == '\u200F' ||
			(r >= '\u202A' && r <= '\u202E') || (r >= '\u2066' && r <= '\u2069'):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func writeJSON(w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func formatSigned(v *float64, decimals int, unit string) string {
	if v == nil {
		return "n/a"
	}
	format := fmt.Sprintf("%%+.%df", decimals)
	if unit == "" {
		return fmt.Sprintf(format, *v)
	}
	return fmt.Sprintf(format+" %s", *v, unit)
}

func renderSummaryHuman(w io.Writer, s *embalses.NationalSummary) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Scope:      %s (%d reservoirs, %d basins)\n", sanitizeText(s.Scope), s.ReservoirCount, s.BasinCount)
	fmt.Fprintf(&buf, "Bulletin:   %s (year %d, week %d)\n", sanitizeText(s.BulletinDate), s.BulletinYear, s.BulletinWeek)
	fmt.Fprintf(&buf, "Reserve:    %.2f / %.2f hm³ (%.2f%%)\n", s.WaterActualHm3, s.WaterTotalHm3, s.ReservePercent)
	if s.WeeklyDeltaHm3 != nil || s.WeeklyDeltaPct != nil {
		fmt.Fprintf(&buf, "Weekly Δ:   %s (%s)\n", formatSigned(s.WeeklyDeltaHm3, 2, "hm³"), formatSigned(s.WeeklyDeltaPct, 2, "pp"))
	}
	if len(s.ByUse) > 0 {
		keys := make([]string, 0, len(s.ByUse))
		for k := range s.ByUse {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Fprintln(&buf, "\nBy use:")
		for _, k := range keys {
			ub := s.ByUse[k]
			fmt.Fprintf(&buf, "  %-16s  %3d reservoirs  %8.2f / %8.2f hm³  (%6.2f%%)\n",
				sanitizeText(k), ub.ReservoirCount, ub.WaterActualHm3, ub.WaterTotalHm3, ub.ReservePercent)
		}
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func renderBasinsHuman(w io.Writer, basins []embalses.BasinSummary) error {
	var buf bytes.Buffer
	if len(basins) == 0 {
		fmt.Fprintln(&buf, "No matching river basins found.")
	} else {
		fmt.Fprintf(&buf, "%-4s  %-32s  %4s  %9s  %9s  %7s  %10s\n", "ID", "BASIN", "CNT", "ACTUAL", "CAPACITY", "RESERVE", "WEEKLY Δ")
		for _, b := range basins {
			fmt.Fprintf(&buf, "%-4d  %-32s  %4d  %9.2f  %9.2f  %6.2f%%  %10s\n",
				b.ID,
				sanitizeText(b.Name),
				b.ReservoirCount,
				b.WaterActualHm3,
				b.WaterTotalHm3,
				b.ReservePercent,
				formatSigned(b.WeeklyDeltaHm3, 2, "hm³"),
			)
		}
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func renderListHuman(w io.Writer, rows []embalses.Reservoir) error {
	var buf bytes.Buffer
	if len(rows) == 0 {
		fmt.Fprintln(&buf, "No matching reservoirs found.")
	} else {
		fmt.Fprintf(&buf, "%-5s  %-28s  %-26s  %8s  %8s  %7s  %9s\n", "ID", "RESERVOIR", "BASIN", "ACTUAL", "CAP(hm³)", "RESERVE", "Δ(hm³)")
		for _, r := range rows {
			fmt.Fprintf(&buf, "%-5d  %-28s  %-26s  %8.2f  %8.2f  %6.2f%%  %9s\n",
				r.ID,
				sanitizeText(r.Name),
				sanitizeText(r.BasinName),
				r.WaterActualHm3,
				r.WaterTotalHm3,
				r.ReservePercent,
				formatSigned(r.WeeklyDeltaHm3, 2, ""),
			)
		}
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func renderReservoirHuman(w io.Writer, r embalses.Reservoir) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Reservoir:  %s (id=%d)\n", sanitizeText(r.Name), r.ID)
	fmt.Fprintf(&buf, "Basin:      %s (id=%d) | Use: %s\n", sanitizeText(r.BasinName), r.BasinID, sanitizeText(r.Use))
	fmt.Fprintf(&buf, "Bulletin:   %s (year %d, week %d)\n", sanitizeText(r.BulletinDate), r.BulletinYear, r.BulletinWeek)
	fmt.Fprintf(&buf, "Reserve:    %.2f / %.2f hm³ (%.2f%%)\n", r.WaterActualHm3, r.WaterTotalHm3, r.ReservePercent)
	if r.WeeklyDeltaHm3 != nil || r.WeeklyDeltaPct != nil {
		fmt.Fprintf(&buf, "Weekly Δ:   %s (%s)\n", formatSigned(r.WeeklyDeltaHm3, 2, "hm³"), formatSigned(r.WeeklyDeltaPct, 2, "pp"))
	}
	if r.EnergyActualGWh != nil || r.EnergyTotalGWh != nil {
		actual := "n/a"
		if r.EnergyActualGWh != nil {
			actual = fmt.Sprintf("%.2f", *r.EnergyActualGWh)
		}
		total := "n/a"
		if r.EnergyTotalGWh != nil {
			total = fmt.Sprintf("%.2f", *r.EnergyTotalGWh)
		}
		pct := ""
		if r.EnergyPercent != nil {
			pct = fmt.Sprintf(" (%.2f%%)", *r.EnergyPercent)
		}
		fmt.Fprintf(&buf, "Energy:     %s / %s GWh%s\n", actual, total, pct)
	}
	if r.Latitude != nil && r.Longitude != nil {
		fmt.Fprintf(&buf, "Position:   %.6f, %.6f\n", *r.Latitude, *r.Longitude)
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func renderHistoryHuman(w io.Writer, h *embalses.ReservoirHistory) error {
	var buf bytes.Buffer
	name := sanitizeText(h.Reservoir.Name)
	if name == "" {
		name = fmt.Sprintf("Reservoir %d", h.Reservoir.ID)
	}
	basin := sanitizeText(h.Reservoir.BasinName)
	if basin != "" {
		fmt.Fprintf(&buf, "History: %s (id=%d, %s) — %d weekly bulletins\n", name, h.Reservoir.ID, basin, h.Count)
	} else {
		fmt.Fprintf(&buf, "History: %s (id=%d) — %d weekly bulletins\n", name, h.Reservoir.ID, h.Count)
	}
	for _, warn := range h.DataQualityWarnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}
	fmt.Fprintf(&buf, "%-10s  %-7s  %9s  %9s  %8s  %9s\n", "DATE(UTC)", "WEEK", "ACTUAL", "CAPACITY", "RESERVE", "Δ(hm³)")
	for _, pt := range h.Points {
		pctStr := "n/a"
		if pt.ReservePercent != nil {
			pctStr = fmt.Sprintf("%6.2f%%", *pt.ReservePercent)
		}
		flag := ""
		if pt.InconsistentSourceRow {
			flag = " *"
		}
		fmt.Fprintf(&buf, "%-10s  %4dW%02d  %9.2f  %9.2f  %8s  %9s%s\n",
			sanitizeText(pt.Date), pt.BulletinYear, pt.BulletinWeek,
			pt.WaterActualHm3, pt.WaterTotalHm3, pctStr,
			formatSigned(pt.WeeklyDeltaHm3, 2, ""), flag,
		)
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func renderCompareHuman(w io.Writer, c *embalses.YearComparison) error {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Compare: %s (id=%d, %s) — Bulletin week %d\n",
		sanitizeText(c.Reservoir.Name), c.Reservoir.ID, sanitizeText(c.Reservoir.BasinName), c.BulletinWeek)
	fmt.Fprintf(&buf, "Current (%d, %s): %.2f / %.2f hm³ (%.2f%%)\n",
		c.Reservoir.BulletinYear, sanitizeText(c.Reservoir.BulletinDate),
		c.Reservoir.WaterActualHm3, c.Reservoir.WaterTotalHm3, c.Reservoir.ReservePercent)
	if c.PrevYearDeltaHm3 != nil {
		fmt.Fprintf(&buf, "Vs %d:              %s (%s)\n",
			c.Reservoir.BulletinYear-1,
			formatSigned(c.PrevYearDeltaHm3, 2, "hm³"),
			formatSigned(c.PrevYearDeltaPct, 2, "pp"))
	}
	if c.MeanWaterHm3 != nil && c.MeanReservePct != nil {
		fmt.Fprintf(&buf, "%d-year mean:        %.2f hm³ (%.2f%%) | Anomaly: %s (%s)\n",
			len(c.PriorYears), *c.MeanWaterHm3, *c.MeanReservePct,
			formatSigned(c.VsMeanDeltaHm3, 2, "hm³"),
			formatSigned(c.VsMeanDeltaPct, 2, "pp"))
	}
	for _, warn := range c.DataQualityWarnings {
		fmt.Fprintf(&buf, "Warning: %s\n", sanitizeText(warn))
	}
	if len(c.PriorYears) > 0 {
		fmt.Fprintf(&buf, "\n%-6s  %-10s  %9s  %9s  %7s\n", "YEAR", "DATE(UTC)", "ACTUAL", "CAPACITY", "RESERVE")
		for _, yp := range c.PriorYears {
			pctStr := "n/a"
			if yp.ReservePercent != nil {
				pctStr = fmt.Sprintf("%6.2f%%", *yp.ReservePercent)
			}
			fmt.Fprintf(&buf, "%-6d  %-10s  %9.2f  %9.2f  %7s\n",
				yp.Year, sanitizeText(yp.Date), yp.WaterActualHm3, yp.WaterTotalHm3, pctStr)
		}
	}
	if len(c.ExcludedYears) > 0 {
		fmt.Fprintln(&buf, "\nExcluded inconsistent source years:")
		for _, yp := range c.ExcludedYears {
			pctStr := "n/a"
			if yp.ReservePercent != nil {
				pctStr = fmt.Sprintf("%.2f%%", *yp.ReservePercent)
			}
			fmt.Fprintf(&buf, "  %d (%s): %.2f / %.2f hm³ (reported %s) — %s\n",
				yp.Year, sanitizeText(yp.Date), yp.WaterActualHm3, yp.WaterTotalHm3, pctStr, sanitizeText(strings.Join(yp.QualityNotes, "; ")))
		}
	}
	_, err := w.Write(buf.Bytes())
	return err
}
