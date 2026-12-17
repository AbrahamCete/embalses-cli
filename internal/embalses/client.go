package embalses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// DefaultBaseURL is MITECO's public ArcGIS FeatureServer base URL for Spain's Boletín Hidrológico.
	DefaultBaseURL = "https://services-eu1.arcgis.com/RvnYk1PBUJ9rrAuT/arcgis/rest/services"

	defaultRequestTimeout = 20 * time.Second
	defaultRetryDelay     = 300 * time.Millisecond
	maxRetryAfterSeconds  = 5
	defaultCacheTTL       = 10 * time.Minute
	maxResponseBytes      = 16 << 20 // 16 MiB safety cap
	maxRedirects          = 5
	maxSnapshotPages      = 8
	maxHistoryPages       = 16
	defaultUserAgent      = "embalses-cli/0.1"
)

const mapaOutFields = "EMBALSE_ID,embalse_nombre,ambito_id,ambito_nombre,agua_actual,agua_total,Porcentaje_Reserva,Variacion_Reserva,Variacion_Porcentaje,Uso,electrico_flag,energia_actual,energia_total,Porcentaje_Energia,fecha,Fecha_str,boletin_anyo,boletin_num"
const totalOutFields = "EMBALSE_ID,embalse_nombre,ambito_id,ambito_nombre,agua_actual,agua_total,Porcentaje_Reserva,Variacion_Reserva,fecha,Fecha_str,boletin_anyo,boletin_num"

var (
	errRedirectPolicy = errors.New("redirect policy violation")
	errMalformedURL   = errors.New("malformed upstream redirect URL")
)

// Client queries MITECO's public keyless ArcGIS REST services for Spain's reservoirs.
type Client struct {
	baseURL    string
	configErr  error
	httpClient *http.Client
	retryDelay time.Duration
	cacheTTL   time.Duration
	userAgent  string
	nowFunc    func() time.Time

	mu          sync.Mutex
	cachedAll   []Reservoir
	cacheExpiry time.Time
	cacheGen    uint64
}

// Option customizes a Client.
type Option func(*Client)

// ValidateBaseURL validates an ArcGIS base URL (absolute http/https, valid host & port,
// no credentials/userinfo, no query/fragment/empty delimiters, no IPv6 zone scopes).
// When loopbackOnly is true, only localhost, 127.0.0.1, or ::1 are accepted (L08).
func ValidateBaseURL(name, raw string, loopbackOnly bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &ValidationError{Message: fmt.Sprintf("%s must not be empty", name)}
	}
	if strings.ContainsAny(trimmed, "?#") {
		return "", &ValidationError{Message: fmt.Sprintf("invalid %s: query and fragment are not allowed in base URL", name)}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", &ValidationError{Message: fmt.Sprintf("invalid %s: must be an absolute http(s) URL", name)}
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", &ValidationError{Message: fmt.Sprintf("invalid %s: scheme must be http or https", name)}
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", &ValidationError{Message: fmt.Sprintf("invalid %s: missing host", name)}
	}
	if u.User != nil {
		return "", &ValidationError{Message: fmt.Sprintf("invalid %s: credentials/userinfo are not allowed in base URL", name)}
	}
	if u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return "", &ValidationError{Message: fmt.Sprintf("invalid %s: query and fragment are not allowed in base URL", name)}
	}
	if strings.Contains(u.Host, "%") {
		return "", &ValidationError{Message: fmt.Sprintf("invalid %s: scoped IPv6 zone literals are not allowed", name)}
	}
	// Reject explicit empty port like "http://127.0.0.1:" (L08).
	if strings.HasSuffix(u.Host, ":") {
		return "", &ValidationError{Message: fmt.Sprintf("invalid %s: empty port is not allowed", name)}
	}
	if p := u.Port(); p != "" {
		portNum, err := strconv.Atoi(p)
		if err != nil || portNum < 1 || portNum > 65535 {
			return "", &ValidationError{Message: fmt.Sprintf("invalid %s: port must be between 1 and 65535", name)}
		}
	}
	if loopbackOnly {
		host := strings.ToLower(u.Hostname())
		allowed := host == "localhost" || host == "127.0.0.1" || host == "::1"
		if !allowed {
			if addr, err := netip.ParseAddr(host); err == nil {
				unmapped := addr.Unmap()
				allowed = unmapped == netip.MustParseAddr("127.0.0.1") || unmapped == netip.MustParseAddr("::1")
			}
		}
		if !allowed {
			return "", &ValidationError{Message: fmt.Sprintf("%s only allows loopback hosts (localhost, 127.0.0.1, ::1)", name)}
		}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// WithBaseURL overrides the MITECO ArcGIS base URL (validated strictly; rejects userinfo/query/fragment).
func WithBaseURL(raw string) Option {
	return func(c *Client) {
		u, err := ValidateBaseURL("EMBALSES_BASE_URL", raw, false)
		if err != nil {
			if c.configErr == nil {
				c.configErr = err
			}
			return
		}
		c.baseURL = u
	}
}

// WithHTTPClient supplies a custom HTTP client (cloned internally so the caller's client is never mutated).
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			cloned := *hc
			c.httpClient = &cloned
		}
	}
}

// WithRetryDelay sets the pause before the single transient retry (0 in tests).
func WithRetryDelay(d time.Duration) Option {
	return func(c *Client) {
		if d >= 0 {
			c.retryDelay = d
		}
	}
}

// WithCacheTTL sets the in-memory TTL for the current bulletin snapshot (0 disables caching).
func WithCacheTTL(d time.Duration) Option {
	return func(c *Client) {
		if d >= 0 {
			c.cacheTTL = d
		}
	}
}

// WithNow supplies a deterministic clock.
func WithNow(fn func() time.Time) Option {
	return func(c *Client) {
		if fn != nil {
			c.nowFunc = fn
		}
	}
}

// NewClient constructs a hardened MITECO Embalses client.
func NewClient(opts ...Option) *Client {
	c := &Client{
		baseURL:    DefaultBaseURL,
		retryDelay: defaultRetryDelay,
		cacheTTL:   defaultCacheTTL,
		userAgent:  defaultUserAgent,
		nowFunc:    time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	if c.httpClient == nil {
		c.httpClient = &http.Client{}
	}
	c.httpClient.Timeout = 0
	c.httpClient.CheckRedirect = sameOriginCheckRedirect
	return c
}

func sameOriginCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) == 0 {
		return nil
	}
	if len(via) >= maxRedirects {
		return fmt.Errorf("%w: stopped after %d redirects", errRedirectPolicy, maxRedirects)
	}
	orig := via[0].URL
	next := req.URL
	if strings.EqualFold(orig.Scheme, "https") && !strings.EqualFold(next.Scheme, "https") {
		return fmt.Errorf("%w: blocked HTTPS downgrade redirect", errRedirectPolicy)
	}
	if !strings.EqualFold(orig.Scheme, next.Scheme) || !sameOriginHostPort(orig, next) {
		return fmt.Errorf("%w: blocked cross-origin redirect", errRedirectPolicy)
	}
	return nil
}

func sameOriginHostPort(a, b *url.URL) bool {
	if !sameCanonicalHost(a.Hostname(), b.Hostname()) {
		return false
	}
	pa, okA := effectivePortNum(a)
	pb, okB := effectivePortNum(b)
	return okA && okB && pa == pb
}

func sameCanonicalHost(ha, hb string) bool {
	if strings.Contains(ha, "%") || strings.Contains(hb, "%") {
		return ha == hb
	}
	addrA, errA := netip.ParseAddr(ha)
	addrB, errB := netip.ParseAddr(hb)
	if errA == nil && errB == nil {
		return addrA.Unmap() == addrB.Unmap()
	}
	return strings.EqualFold(ha, hb)
}

func effectivePortNum(u *url.URL) (int, bool) {
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return 0, false
		}
		return n, true
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return 443, true
	case "http":
		return 80, true
	default:
		return 0, false
	}
}

// AllReservoirs fetches the complete current Spanish bulletin from MITECO's Embalses_Mapa,
// paging to exhaustion if needed, enforcing consistent bulletin date/year/week, and rejecting
// conflicting duplicate reservoir IDs before caching (M02).
func (c *Client) AllReservoirs(ctx context.Context) ([]Reservoir, error) {
	if c.configErr != nil {
		return nil, c.configErr
	}
	if err := ctx.Err(); err != nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("request canceled: %v", err), Err: err}
	}

	var fetchGen uint64
	if c.cacheTTL > 0 {
		c.mu.Lock()
		if len(c.cachedAll) > 0 && c.nowFunc().Before(c.cacheExpiry) {
			cp := make([]Reservoir, len(c.cachedAll))
			for i, r := range c.cachedAll {
				cp[i] = cloneReservoir(r)
			}
			c.mu.Unlock()
			return cp, nil
		}
		c.cacheGen++
		fetchGen = c.cacheGen
		c.mu.Unlock()
	}

	rawFeats := make([]rawFeature, 0, 400)
	offset := 0
	for page := 0; page < maxSnapshotPages; page++ {
		params := url.Values{
			"where":          {"1=1"},
			"outFields":      {mapaOutFields},
			"returnGeometry": {"true"},
			"outSR":          {"4326"},
			"orderByFields":  {"EMBALSE_ID ASC"},
			"f":              {"json"},
		}
		if offset > 0 {
			params.Set("resultOffset", strconv.Itoa(offset))
		}
		resp, err := c.queryArcGIS(ctx, "/Embalses_Mapa/FeatureServer/0/query", "GET /Embalses_Mapa/FeatureServer/0/query", params)
		if err != nil {
			return nil, err
		}
		feats := *resp.Features
		rawFeats = append(rawFeats, feats...)
		if !resp.ExceededTransferLimit {
			break
		}
		if len(feats) == 0 || page == maxSnapshotPages-1 {
			return nil, &UpstreamError{Message: "incomplete MITECO Embalses_Mapa snapshot: transfer limit remained unresolved"}
		}
		offset += len(feats)
	}
	if len(rawFeats) == 0 {
		return nil, &UpstreamError{Message: "malformed MITECO Embalses_Mapa response: zero features"}
	}

	byID := make(map[int]Reservoir, len(rawFeats))
	var expectedDate string
	var expectedYear, expectedWeek int
	for _, feat := range rawFeats {
		r, err := normalizeReservoir(feat)
		if err != nil {
			return nil, err
		}
		if expectedDate == "" {
			expectedDate = r.BulletinDate
			expectedYear = r.BulletinYear
			expectedWeek = r.BulletinWeek
		} else if r.BulletinDate != expectedDate || r.BulletinYear != expectedYear || r.BulletinWeek != expectedWeek {
			return nil, &UpstreamError{
				Message: fmt.Sprintf("inconsistent MITECO snapshot bulletin dates: reservoir %d has %s (Y%d/W%d), expected %s (Y%d/W%d)",
					r.ID, r.BulletinDate, r.BulletinYear, r.BulletinWeek, expectedDate, expectedYear, expectedWeek),
			}
		}
		if prev, dup := byID[r.ID]; dup {
			if !reservoirEquivalent(prev, r) {
				return nil, &UpstreamError{
					Message: fmt.Sprintf("conflicting duplicate EMBALSE_ID=%d in Embalses_Mapa snapshot (%.2f vs %.2f hm3)", r.ID, prev.WaterActualHm3, r.WaterActualHm3),
				}
			}
			continue
		}
		byID[r.ID] = r
	}

	out := make([]Reservoir, 0, len(byID))
	for _, r := range byID {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })

	if c.cacheTTL > 0 {
		c.mu.Lock()
		if fetchGen >= c.cacheGen {
			stored := make([]Reservoir, len(out))
			for i, r := range out {
				stored[i] = cloneReservoir(r)
			}
			c.cachedAll = stored
			c.cacheExpiry = c.nowFunc().Add(c.cacheTTL)
		}
		c.mu.Unlock()
	}
	return out, nil
}

// Basins lists all Spanish river basins (ámbitos) with aggregated reserves, optionally filtered by query.
func (c *Client) Basins(ctx context.Context, search string) ([]BasinSummary, error) {
	all, err := c.AllReservoirs(ctx)
	if err != nil {
		return nil, err
	}
	basins, err := buildBasinSummaries(all)
	if err != nil {
		return nil, err
	}
	q := FoldText(search)
	if q == "" {
		return basins, nil
	}
	filtered := make([]BasinSummary, 0, len(basins))
	for _, b := range basins {
		if strings.Contains(FoldText(b.Name), q) {
			filtered = append(filtered, b)
		}
	}
	return filtered, nil
}

// ResolveBasin resolves a basin query (numeric ámbito ID or accent-insensitive name) to one BasinSummary.
func (c *Client) ResolveBasin(ctx context.Context, query string) (BasinSummary, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return BasinSummary{}, &ValidationError{Message: "basin query or numeric ID is required"}
	}
	basins, err := c.Basins(ctx, "")
	if err != nil {
		return BasinSummary{}, err
	}
	if id, err := strconv.Atoi(q); err == nil && id > 0 {
		for _, b := range basins {
			if b.ID == id {
				return b, nil
			}
		}
		return BasinSummary{}, &NotFoundError{Message: fmt.Sprintf("basin id %d not found", id)}
	}
	fq := FoldText(q)
	var exact, matches []BasinSummary
	for _, b := range basins {
		fn := FoldText(b.Name)
		if fn == fq {
			exact = append(exact, b)
		}
		if strings.Contains(fn, fq) {
			matches = append(matches, b)
		}
	}
	if len(exact) == 1 {
		return exact[0], nil
	}
	if len(matches) == 0 {
		return BasinSummary{}, &NotFoundError{Message: fmt.Sprintf("no river basin matching %q", q)}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	cands := make([]Candidate, 0, len(matches))
	for _, m := range matches {
		cands = append(cands, Candidate{ID: m.ID, Name: m.Name})
	}
	return BasinSummary{}, &AmbiguousMatchError{Kind: "basin", Query: q, TotalMatches: len(matches), Candidates: cands}
}

// Summary computes peninsular Spain's national water reserve summary, or one river basin's summary.
func (c *Client) Summary(ctx context.Context, basinQuery string) (*NationalSummary, error) {
	all, err := c.AllReservoirs(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(basinQuery) == "" {
		return buildNationalSummary("España (peninsular)", 0, all)
	}
	basin, err := c.ResolveBasin(ctx, basinQuery)
	if err != nil {
		return nil, err
	}
	rows := make([]Reservoir, 0, basin.ReservoirCount)
	for _, r := range all {
		if r.BasinID == basin.ID {
			rows = append(rows, r)
		}
	}
	return buildNationalSummary(basin.Name, basin.ID, rows)
}

// ListReservoirs filters and sorts the current reservoirs snapshot.
func (c *Client) ListReservoirs(ctx context.Context, opts ListOptions) ([]Reservoir, error) {
	if opts.Limit < 0 {
		return nil, &ValidationError{Message: "limit must be >= 0"}
	}
	useFilter, err := NormalizeUse(opts.Use)
	if err != nil {
		return nil, err
	}
	sortMode, err := NormalizeSort(opts.Sort)
	if err != nil {
		return nil, err
	}
	all, err := c.AllReservoirs(ctx)
	if err != nil {
		return nil, err
	}

	var basinID int
	if strings.TrimSpace(opts.Basin) != "" {
		b, err := c.ResolveBasin(ctx, opts.Basin)
		if err != nil {
			return nil, err
		}
		basinID = b.ID
	}

	fq := FoldText(opts.Search)
	filtered := make([]Reservoir, 0, len(all))
	for _, r := range all {
		if basinID != 0 && r.BasinID != basinID {
			continue
		}
		if useFilter != "" && !strings.EqualFold(FoldText(r.Use), FoldText(useFilter)) {
			continue
		}
		if fq != "" && !strings.Contains(FoldText(r.Name), fq) && !strings.Contains(FoldText(r.BasinName), fq) {
			continue
		}
		filtered = append(filtered, cloneReservoir(r))
	}

	deltaVal := func(p *float64) float64 {
		if p == nil {
			return 0
		}
		return *p
	}
	sort.Slice(filtered, func(i, j int) bool {
		a, b := filtered[i], filtered[j]
		switch sortMode {
		case "percent-desc":
			if a.ReservePercent != b.ReservePercent {
				return a.ReservePercent > b.ReservePercent
			}
		case "water-desc":
			if a.WaterActualHm3 != b.WaterActualHm3 {
				return a.WaterActualHm3 > b.WaterActualHm3
			}
		case "capacity-desc":
			if a.WaterTotalHm3 != b.WaterTotalHm3 {
				return a.WaterTotalHm3 > b.WaterTotalHm3
			}
		case "delta-asc":
			if deltaVal(a.WeeklyDeltaHm3) != deltaVal(b.WeeklyDeltaHm3) {
				return deltaVal(a.WeeklyDeltaHm3) < deltaVal(b.WeeklyDeltaHm3)
			}
		case "delta-desc":
			if deltaVal(a.WeeklyDeltaHm3) != deltaVal(b.WeeklyDeltaHm3) {
				return deltaVal(a.WeeklyDeltaHm3) > deltaVal(b.WeeklyDeltaHm3)
			}
		case "name":
			na, nb := FoldText(a.Name), FoldText(b.Name)
			if na != nb {
				return na < nb
			}
		default: // percent-asc
			if a.ReservePercent != b.ReservePercent {
				return a.ReservePercent < b.ReservePercent
			}
		}
		return a.ID < b.ID
	})

	if opts.Limit > 0 && len(filtered) > opts.Limit {
		filtered = filtered[:opts.Limit]
	}
	return filtered, nil
}

// ResolveReservoir resolves a numeric EMBALSE_ID or accent-insensitive name to a current Reservoir.
func (c *Client) ResolveReservoir(ctx context.Context, query string) (Reservoir, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return Reservoir{}, &ValidationError{Message: "reservoir name or numeric ID is required"}
	}
	all, err := c.AllReservoirs(ctx)
	if err != nil {
		return Reservoir{}, err
	}
	if id, err := strconv.Atoi(q); err == nil && id > 0 {
		for _, r := range all {
			if r.ID == id {
				return cloneReservoir(r), nil
			}
		}
		return Reservoir{}, &NotFoundError{Message: fmt.Sprintf("reservoir id %d not found in current MITECO bulletin", id)}
	}

	fq := FoldText(q)
	type scored struct {
		r    Reservoir
		rank int
	}
	var matches []scored
	for _, r := range all {
		fn := FoldText(r.Name)
		rank := -1
		switch {
		case fn == fq:
			rank = 0
		case strings.HasPrefix(fn, fq):
			rank = 1
		case containsToken(fn, fq):
			rank = 2
		case strings.Contains(fn, fq):
			rank = 3
		}
		if rank >= 0 {
			matches = append(matches, scored{r: r, rank: rank})
		}
	}
	if len(matches) == 0 {
		return Reservoir{}, &NotFoundError{Message: fmt.Sprintf("no reservoir matching %q", q)}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].rank != matches[j].rank {
			return matches[i].rank < matches[j].rank
		}
		return FoldText(matches[i].r.Name) < FoldText(matches[j].r.Name)
	})
	if len(matches) == 1 {
		return cloneReservoir(matches[0].r), nil
	}
	if matches[0].rank == 0 && (len(matches) == 1 || matches[1].rank > 0) {
		return cloneReservoir(matches[0].r), nil
	}

	total := len(matches)
	if len(matches) > 10 {
		matches = matches[:10]
	}
	cands := make([]Candidate, len(matches))
	for i, m := range matches {
		cands[i] = Candidate{ID: m.r.ID, Name: m.r.Name, Basin: m.r.BasinName}
	}
	return Reservoir{}, &AmbiguousMatchError{Kind: "reservoir", Query: q, TotalMatches: total, Candidates: cands}
}

// ResolveHistoryTarget resolves a reservoir name or numeric ID for History queries.
// Positive numeric IDs missing from the current Embalses_Mapa bulletin are still accepted
// as historical-only targets so retired reservoirs (e.g. Castilseras ID 83) can be queried (M05).
func (c *Client) ResolveHistoryTarget(ctx context.Context, query string) (ReservoirRef, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return ReservoirRef{}, &ValidationError{Message: "reservoir name or numeric ID is required"}
	}
	res, err := c.ResolveReservoir(ctx, q)
	if err == nil {
		return ReservoirRef{
			ID:                res.ID,
			Name:              res.Name,
			BasinID:           res.BasinID,
			BasinName:         res.BasinName,
			InCurrentBulletin: true,
		}, nil
	}
	var nf *NotFoundError
	if errors.As(err, &nf) {
		if id, parseErr := strconv.Atoi(q); parseErr == nil && id > 0 {
			return ReservoirRef{ID: id, InCurrentBulletin: false}, nil
		}
	}
	return ReservoirRef{}, err
}

// History retrieves a reservoir's deduplicated weekly historical series from Embalses_Total.
// Validates date bounds BEFORE I/O (M06), pushes the UTC date range into ArcGIS `where` (H01),
// and paginates until enough unique valid in-range dates (+ ties) or confirmed exhaustion.
func (c *Client) History(ctx context.Context, ref ReservoirRef, opts HistoryOptions) (*ReservoirHistory, error) {
	if c.configErr != nil {
		return nil, c.configErr
	}
	if ref.ID <= 0 {
		return nil, &ValidationError{Message: "reservoir ID must be a positive integer"}
	}
	if opts.Weeks < 0 || opts.Weeks > 2500 {
		return nil, &ValidationError{Message: "weeks must be between 0 and 2500"}
	}
	fromTime, toTime, err := ValidateDateRange(opts.From, opts.To)
	if err != nil {
		return nil, err
	}

	clauses := []string{fmt.Sprintf("EMBALSE_ID=%d", ref.ID)}
	if !fromTime.IsZero() {
		clauses = append(clauses, fmt.Sprintf("fecha >= DATE '%s'", fromTime.Format("2006-01-02")))
	}
	if !toTime.IsZero() {
		nextDay := toTime.AddDate(0, 0, 1)
		clauses = append(clauses, fmt.Sprintf("fecha < DATE '%s'", nextDay.Format("2006-01-02")))
	}
	where := strings.Join(clauses, " AND ")

	features, err := c.queryTotalHistory(ctx, where, opts.Weeks, fromTime, toTime)
	if err != nil {
		return nil, err
	}
	return normalizeHistoryFeatures(ref, features, opts, fromTime, toTime)
}

// CompareYears compares a reservoir's current bulletin week (boletin_num) against the
// same bulletin week in the prior N years (1..35, default 10).
// Source rows with inconsistent volume/percentage ratios are excluded from derived means and
// surfaced explicitly in ExcludedYears and DataQualityWarnings (H03); unrounded values are
// averaged before final rounding (L05); multiple distinct dates for one year/week fail (M04).
func (c *Client) CompareYears(ctx context.Context, res Reservoir, years int) (*YearComparison, error) {
	if c.configErr != nil {
		return nil, c.configErr
	}
	if res.ID <= 0 {
		return nil, &ValidationError{Message: "reservoir ID must be a positive integer"}
	}
	if years <= 0 || years > 35 {
		return nil, &ValidationError{Message: "years must be between 1 and 35"}
	}
	if res.BulletinWeek <= 0 || res.BulletinYear <= 0 {
		return nil, &UpstreamError{Message: fmt.Sprintf("reservoir %d missing bulletin_year or bulletin_week", res.ID)}
	}

	minYear := res.BulletinYear - years
	where := fmt.Sprintf("EMBALSE_ID=%d AND boletin_num=%d AND boletin_anyo>=%d AND boletin_anyo<%d",
		res.ID, res.BulletinWeek, minYear, res.BulletinYear)
	features, err := c.queryTotalHistory(ctx, where, 0, time.Time{}, time.Time{})
	if err != nil {
		return nil, err
	}

	ref := ReservoirRef{ID: res.ID, Name: res.Name, BasinID: res.BasinID, BasinName: res.BasinName, InCurrentBulletin: true}
	hist, err := normalizeHistoryFeatures(ref, features, HistoryOptions{}, time.Time{}, time.Time{})
	if err != nil {
		return nil, err
	}

	validByYear := make(map[int]YearPoint, len(hist.Points))
	excludedByYear := make(map[int]YearPoint)
	seenYearDate := make(map[int]string, len(hist.Points))

	for _, pt := range hist.Points {
		// M04: Enforce exact bulletin week and year bounds on returned rows.
		if pt.BulletinWeek != res.BulletinWeek || pt.BulletinYear < minYear || pt.BulletinYear >= res.BulletinYear {
			return nil, &UpstreamError{
				Message: fmt.Sprintf("compare response returned unexpected year/week Y%d/W%d (expected %d<=Y<%d, W%d)",
					pt.BulletinYear, pt.BulletinWeek, minYear, res.BulletinYear, res.BulletinWeek),
			}
		}
		if prevDate, exists := seenYearDate[pt.BulletinYear]; exists && prevDate != pt.Date {
			return nil, &UpstreamError{
				Message: fmt.Sprintf("conflicting multiple dates (%s and %s) for reservoir %d year %d week %d",
					prevDate, pt.Date, res.ID, pt.BulletinYear, pt.BulletinWeek),
			}
		}
		seenYearDate[pt.BulletinYear] = pt.Date

		yp := YearPoint{
			Year:                  pt.BulletinYear,
			Date:                  pt.Date,
			BulletinWeek:          pt.BulletinWeek,
			WaterActualHm3:        pt.WaterActualHm3,
			WaterTotalHm3:         pt.WaterTotalHm3,
			ReservePercent:        pt.ReservePercent,
			ComputedPercent:       pt.ComputedPercent,
			InconsistentSourceRow: pt.InconsistentSourceRow,
			QualityNotes:          pt.QualityNotes,
			rawActual:             pt.rawActual,
			rawPct:                pt.rawPct,
		}
		if pt.InconsistentSourceRow || pt.ReservePercent == nil {
			excludedByYear[pt.BulletinYear] = yp
		} else {
			validByYear[pt.BulletinYear] = yp
		}
	}

	prior := make([]YearPoint, 0, len(validByYear))
	for _, yp := range validByYear {
		prior = append(prior, yp)
	}
	sort.Slice(prior, func(i, j int) bool { return prior[i].Year > prior[j].Year })

	excluded := make([]YearPoint, 0, len(excludedByYear))
	for _, yp := range excludedByYear {
		excluded = append(excluded, yp)
	}
	sort.Slice(excluded, func(i, j int) bool { return excluded[i].Year > excluded[j].Year })

	if len(prior) == 0 && len(excluded) == 0 {
		return nil, &NotFoundError{Message: fmt.Sprintf("no prior-year week-%d records found for reservoir %d (%s)", res.BulletinWeek, res.ID, res.Name)}
	}

	var warnings []string
	if len(excluded) > 0 {
		yrs := make([]string, len(excluded))
		for i, e := range excluded {
			yrs[i] = strconv.Itoa(e.Year)
		}
		warnings = append(warnings, fmt.Sprintf("excluded %d inconsistent prior-year observation(s) from mean/anomaly calculations (years: %s)", len(excluded), strings.Join(yrs, ", ")))
	}

	cmp := &YearComparison{
		Reservoir:           cloneReservoir(res),
		BulletinWeek:        res.BulletinWeek,
		YearsRequested:      years,
		PriorYears:          prior,
		ExcludedYears:       excluded,
		DataQualityWarnings: warnings,
		Source:              sourceMITECO,
	}

	if len(prior) > 0 {
		// L05: Aggregate unrounded validated values, then round final outputs once.
		var sumWater, sumPct float64
		for _, yp := range prior {
			sumWater += yp.rawActual
			sumPct += yp.rawPct
		}
		meanWaterRaw := sumWater / float64(len(prior))
		meanPctRaw := sumPct / float64(len(prior))
		meanWater, ok1 := safeRound(meanWaterRaw, 2)
		meanPct, ok2 := safeRound(meanPctRaw, 2)
		vsMeanWater, ok3 := safeRound(res.rawWaterActual-meanWaterRaw, 2)
		vsMeanPct, ok4 := safeRound(res.rawReservePercent-meanPctRaw, 2)
		if !ok1 || !ok2 || !ok3 || !ok4 {
			return nil, &UpstreamError{Message: fmt.Sprintf("comparison statistics overflowed for reservoir %d", res.ID)}
		}
		cmp.MeanWaterHm3 = &meanWater
		cmp.MeanReservePct = &meanPct
		cmp.VsMeanDeltaHm3 = &vsMeanWater
		cmp.VsMeanDeltaPct = &vsMeanPct
	}

	if prev, ok := validByYear[res.BulletinYear-1]; ok {
		dw, ok1 := safeRound(res.rawWaterActual-prev.rawActual, 2)
		dp, ok2 := safeRound(res.rawReservePercent-prev.rawPct, 2)
		if !ok1 || !ok2 {
			return nil, &UpstreamError{Message: fmt.Sprintf("previous-year delta overflowed for reservoir %d", res.ID)}
		}
		cmp.PrevYearDeltaHm3 = &dw
		cmp.PrevYearDeltaPct = &dp
	}
	return cmp, nil
}

// queryTotalHistory paginates Embalses_Total until either confirmed exhaustion or
// strictly MORE than targetUniqueWeeks unique in-range dates have been seen (so all
// duplicate ties on the boundary cutoff date are guaranteed captured, H01).
// Fails with *UpstreamError if transfer limit remains unresolved after maxHistoryPages or no progress.
func (c *Client) queryTotalHistory(ctx context.Context, where string, targetUniqueWeeks int, fromTime, toTime time.Time) ([]rawFeature, error) {
	all := make([]rawFeature, 0, 128)
	uniqueDates := make(map[string]struct{}, 64)
	offset := 0
	for page := 0; page < maxHistoryPages; page++ {
		params := url.Values{
			"where":          {where},
			"outFields":      {totalOutFields},
			"orderByFields":  {"fecha DESC"},
			"returnGeometry": {"false"},
			"f":              {"json"},
		}
		if offset > 0 {
			params.Set("resultOffset", strconv.Itoa(offset))
		}
		if targetUniqueWeeks > 0 {
			want := targetUniqueWeeks*3 + 16
			if want < 120 {
				want = 120
			}
			if want < 2000 {
				params.Set("resultRecordCount", strconv.Itoa(want))
			}
		}

		resp, err := c.queryArcGIS(ctx, "/Embalses_Total/FeatureServer/0/query", "GET /Embalses_Total/FeatureServer/0/query", params)
		if err != nil {
			return nil, err
		}
		feats := *resp.Features
		all = append(all, feats...)

		for _, f := range feats {
			ts, ds, ok := parseBulletinDateUTC(f.Attributes.Fecha, f.Attributes.FechaStr)
			if !ok {
				continue
			}
			if !fromTime.IsZero() && ts.Before(fromTime) {
				continue
			}
			if !toTime.IsZero() && ts.After(toTime) {
				continue
			}
			uniqueDates[ds] = struct{}{}
		}

		if !resp.ExceededTransferLimit {
			break
		}
		// Only stop early when we have seen STRICTLY more than targetUniqueWeeks unique dates,
		// ensuring all same-date ties at the cutoff boundary have already been fetched.
		if targetUniqueWeeks > 0 && len(uniqueDates) > targetUniqueWeeks {
			break
		}
		if len(feats) == 0 || page == maxHistoryPages-1 {
			return nil, &UpstreamError{Message: "incomplete MITECO Embalses_Total query: transfer limit remained unresolved"}
		}
		offset += len(feats)
	}
	return all, nil
}

func (c *Client) queryArcGIS(ctx context.Context, path, routeLabel string, params url.Values) (*rawQueryResponse, error) {
	rawURL := c.baseURL + path + "?" + params.Encode()
	body, err := c.doGet(ctx, rawURL, routeLabel)
	if err != nil {
		return nil, err
	}
	// M03: Reject invalid UTF-8 bytes in upstream JSON instead of accepting replacement characters.
	if !utf8.Valid(body) {
		return nil, &UpstreamError{Message: fmt.Sprintf("invalid UTF-8 in ArcGIS response (%s)", routeLabel)}
	}
	var resp rawQueryResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("invalid ArcGIS JSON (%s): %v", routeLabel, err), Err: err}
	}
	if resp.Error != nil {
		msg := strings.TrimSpace(resp.Error.Message)
		if msg == "" {
			msg = "unknown ArcGIS error"
		}
		return nil, &UpstreamError{
			StatusCode: resp.Error.Code,
			Message:    fmt.Sprintf("MITECO ArcGIS error on %s (code %d): %s", routeLabel, resp.Error.Code, msg),
		}
	}
	if resp.Features == nil {
		return nil, &UpstreamError{Message: fmt.Sprintf("malformed ArcGIS response (%s): missing features array", routeLabel)}
	}
	return &resp, nil
}

func (c *Client) doGet(ctx context.Context, rawURL, routeLabel string) ([]byte, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultRequestTimeout)
		defer cancel()
	}

	const maxAttempts = 2
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return nil, &UpstreamError{Message: fmt.Sprintf("request canceled (%s): %v", routeLabel, ctx.Err()), Err: ctx.Err()}
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, &UpstreamError{Message: fmt.Sprintf("failed to build request (%s)", routeLabel)}
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", c.userAgent)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, &UpstreamError{Message: fmt.Sprintf("request timed out or canceled (%s): %v", routeLabel, ctx.Err()), Err: ctx.Err()}
			}
			if errors.Is(err, errRedirectPolicy) {
				return nil, &UpstreamError{Message: fmt.Sprintf("redirect blocked (%s): %v", routeLabel, errRedirectPolicy), Err: errRedirectPolicy}
			}
			// M09: Malformed redirect Location fails url.Parse before CheckRedirect; never retry or echo raw Location URL!
			if isMalformedRedirectLocationError(err) {
				return nil, &UpstreamError{Message: fmt.Sprintf("malformed upstream redirect target (%s)", routeLabel), Err: errMalformedURL}
			}
			lastErr = &UpstreamError{Message: fmt.Sprintf("network error calling %s: %s", routeLabel, classifyTransportError(err))}
			if attempt < maxAttempts {
				if !sleepContext(ctx, c.retryDelay) {
					return nil, &UpstreamError{Message: fmt.Sprintf("request timed out or canceled during retry backoff (%s): %v", routeLabel, ctx.Err()), Err: ctx.Err()}
				}
				continue
			}
			return nil, lastErr
		}

		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
			retryAfter := strings.TrimSpace(resp.Header.Get("Retry-After"))
			_ = resp.Body.Close()
			msg := fmt.Sprintf("upstream blocked or rate-limited %s (HTTP %d)", routeLabel, resp.StatusCode)
			if retryAfter != "" {
				msg += fmt.Sprintf(" (Retry-After: %s)", retryAfter)
			}
			return nil, &UpstreamError{
				Message:    msg,
				StatusCode: resp.StatusCode,
				Blocked:    true,
				RetryAfter: retryAfter,
			}
		}

		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			_ = resp.Body.Close()
			return nil, &UpstreamError{
				Message:    fmt.Sprintf("unexpected HTTP status %d (%s)", resp.StatusCode, routeLabel),
				StatusCode: resp.StatusCode,
			}
		}

		if resp.StatusCode >= 500 && resp.StatusCode <= 599 {
			retryAfterHeader := strings.TrimSpace(resp.Header.Get("Retry-After"))
			_ = resp.Body.Close()
			msg := fmt.Sprintf("upstream server error on %s (HTTP %d)", routeLabel, resp.StatusCode)
			if retryAfterHeader != "" {
				msg += fmt.Sprintf(" (Retry-After: %s)", retryAfterHeader)
			}
			lastErr = &UpstreamError{Message: msg, StatusCode: resp.StatusCode, RetryAfter: retryAfterHeader}
			if attempt < maxAttempts {
				delay := c.retryDelay
				if resp.StatusCode == http.StatusServiceUnavailable && retryAfterHeader != "" {
					raDelay, ok := parseRetryAfter(retryAfterHeader, c.nowFunc())
					if !ok || !fitsInDeadline(ctx, raDelay) {
						return nil, lastErr
					}
					delay = raDelay
				}
				if !sleepContext(ctx, delay) {
					return nil, &UpstreamError{Message: fmt.Sprintf("request timed out or canceled during retry backoff (%s): %v", routeLabel, ctx.Err()), StatusCode: resp.StatusCode, RetryAfter: retryAfterHeader, Err: ctx.Err()}
				}
				continue
			}
			return nil, lastErr
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_ = resp.Body.Close()
			return nil, &UpstreamError{Message: fmt.Sprintf("unexpected HTTP status %d (%s)", resp.StatusCode, routeLabel), StatusCode: resp.StatusCode}
		}

		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = &UpstreamError{Message: fmt.Sprintf("failed reading response body (%s): %s", routeLabel, classifyTransportError(readErr)), StatusCode: resp.StatusCode}
			if attempt < maxAttempts {
				if !sleepContext(ctx, c.retryDelay) {
					return nil, &UpstreamError{Message: fmt.Sprintf("request timed out or canceled during retry backoff (%s): %v", routeLabel, ctx.Err()), Err: ctx.Err()}
				}
				continue
			}
			return nil, lastErr
		}
		if int64(len(data)) > maxResponseBytes {
			return nil, &UpstreamError{Message: fmt.Sprintf("upstream response exceeded %d-byte safety limit (%s)", maxResponseBytes, routeLabel), StatusCode: resp.StatusCode}
		}
		return data, nil
	}
	if lastErr == nil {
		lastErr = errors.New("request failed without details")
	}
	return nil, lastErr
}

// isMalformedRedirectLocationError detects net/http failures caused by unparseable Location headers (M09).
func isMalformedRedirectLocationError(err error) bool {
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		var innerURL *url.Error
		if errors.As(uerr.Err, &innerURL) {
			return true
		}
		msg := uerr.Err.Error()
		if strings.Contains(msg, "failed to parse Location header") || strings.Contains(msg, "invalid URL escape") || strings.Contains(msg, "invalid port") {
			return true
		}
	}
	return false
}

// classifyTransportError produces a safe diagnostic string without ever echoing raw URLs/credentials (M09).
func classifyTransportError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "unexpected EOF"
	}
	var uerr *url.Error
	if errors.As(err, &uerr) {
		if uerr.Timeout() {
			return "timeout"
		}
		if uerr.Err != nil {
			var inner *url.Error
			if errors.As(uerr.Err, &inner) {
				return "invalid URL"
			}
		}
	}
	return "connection or transport failure"
}

// parseRetryAfter strictly parses RFC 9110 unsigned decimal delay-seconds (comparing against
// maxRetryAfterSeconds BEFORE multiplying by time.Second to prevent int64 wrap, L07)
// or an HTTP-date within the cap.
func parseRetryAfter(val string, now time.Time) (time.Duration, bool) {
	s := strings.TrimSpace(val)
	if s == "" {
		return 0, false
	}
	isDigits := true
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			isDigits = false
			break
		}
	}
	if isDigits {
		secs, err := strconv.ParseUint(s, 10, 64)
		if err != nil || secs > maxRetryAfterSeconds {
			return 0, false
		}
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(s); err == nil {
		d := t.Sub(now)
		if d < 0 {
			d = 0
		}
		if d > time.Duration(maxRetryAfterSeconds)*time.Second {
			return 0, false
		}
		return d, true
	}
	return 0, false
}

func fitsInDeadline(ctx context.Context, d time.Duration) bool {
	deadline, ok := ctx.Deadline()
	if !ok {
		return true
	}
	return time.Until(deadline) > d
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
