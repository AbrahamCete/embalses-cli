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
)

const (
	// DefaultBaseURL is MITECO's public ArcGIS FeatureServer base URL for Spain's Boletín Hidrológico.
	DefaultBaseURL = "https://services-eu1.arcgis.com/RvnYk1PBUJ9rrAuT/arcgis/rest/services"

	defaultRequestTimeout = 20 * time.Second
	defaultRetryDelay     = 300 * time.Millisecond
	maxRetryAfterSleep    = 5 * time.Second
	defaultCacheTTL       = 10 * time.Minute
	maxResponseBytes      = 16 << 20 // 16 MiB safety cap
	maxRedirects          = 5
	maxHistoryPages       = 8
	defaultUserAgent      = "embalses-cli/0.1"
)

const mapaOutFields = "EMBALSE_ID,embalse_nombre,ambito_id,ambito_nombre,agua_actual,agua_total,Porcentaje_Reserva,Variacion_Reserva,Variacion_Porcentaje,Uso,electrico_flag,energia_actual,energia_total,Porcentaje_Energia,fecha,Fecha_str,boletin_anyo,boletin_num"
const totalOutFields = "EMBALSE_ID,embalse_nombre,ambito_id,ambito_nombre,agua_actual,agua_total,Porcentaje_Reserva,Variacion_Reserva,fecha,Fecha_str,boletin_anyo,boletin_num"

var errRedirectPolicy = errors.New("redirect policy violation")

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
// no credentials/userinfo, no query/fragment, no IPv6 zone scopes). When loopbackOnly is
// true, only localhost, 127.0.0.1, or ::1 are accepted.
func ValidateBaseURL(name, raw string, loopbackOnly bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &ValidationError{Message: fmt.Sprintf("%s must not be empty", name)}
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
	if u.RawQuery != "" || u.Fragment != "" {
		return "", &ValidationError{Message: fmt.Sprintf("invalid %s: query and fragment are not allowed in base URL", name)}
	}
	if strings.Contains(u.Host, "%") {
		return "", &ValidationError{Message: fmt.Sprintf("invalid %s: scoped IPv6 zone literals are not allowed", name)}
	}
	if p := u.Port(); p != "" {
		portNum, err := strconv.Atoi(p)
		if err != nil || portNum < 1 || portNum > 65535 {
			return "", &ValidationError{Message: fmt.Sprintf("invalid %s: port must be between 1 and 65535", name)}
		}
	}
	if loopbackOnly {
		host := strings.ToLower(u.Hostname())
		isLoopback := host == "localhost"
		if addr, err := netip.ParseAddr(host); err == nil && addr.IsLoopback() {
			isLoopback = true
		}
		if !isLoopback {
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
		return fmt.Errorf("%w: blocked HTTPS downgrade redirect from %s", errRedirectPolicy, orig.Host)
	}
	if !strings.EqualFold(orig.Scheme, next.Scheme) || !sameOriginHostPort(orig, next) {
		return fmt.Errorf("%w: blocked cross-origin redirect from %s://%s to %s://%s", errRedirectPolicy, orig.Scheme, orig.Host, next.Scheme, next.Host)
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

// AllReservoirs fetches all current Spanish reservoirs from MITECO's Embalses_Mapa FeatureServer.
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

	params := url.Values{
		"where":          {"1=1"},
		"outFields":      {mapaOutFields},
		"returnGeometry": {"true"},
		"outSR":          {"4326"},
		"f":              {"json"},
	}
	resp, err := c.queryArcGIS(ctx, "/Embalses_Mapa/FeatureServer/0/query", "GET /Embalses_Mapa/FeatureServer/0/query", params)
	if err != nil {
		return nil, err
	}
	if len(resp.Features) == 0 {
		return nil, &UpstreamError{Message: "malformed MITECO Embalses_Mapa response: zero features"}
	}

	out := make([]Reservoir, 0, len(resp.Features))
	seen := make(map[int]struct{}, len(resp.Features))
	for _, feat := range resp.Features {
		r, err := normalizeReservoir(feat)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[r.ID]; dup {
			continue
		}
		seen[r.ID] = struct{}{}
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
	basins := buildBasinSummaries(all)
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

// Summary computes Spain's national water reserve summary, or one river basin's summary when basinQuery is set.
func (c *Client) Summary(ctx context.Context, basinQuery string) (*NationalSummary, error) {
	all, err := c.AllReservoirs(ctx)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(basinQuery) == "" {
		return buildNationalSummary("España", 0, all), nil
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
	return buildNationalSummary(basin.Name, basin.ID, rows), nil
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

// ResolveReservoir resolves a numeric EMBALSE_ID or accent-insensitive name to a single Reservoir.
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
		return Reservoir{}, &NotFoundError{Message: fmt.Sprintf("reservoir id %d not found in MITECO catalog", id)}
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

// History retrieves a reservoir's deduplicated weekly historical series from Embalses_Total.
func (c *Client) History(ctx context.Context, res Reservoir, opts HistoryOptions) (*ReservoirHistory, error) {
	if c.configErr != nil {
		return nil, c.configErr
	}
	if res.ID <= 0 {
		return nil, &ValidationError{Message: "reservoir ID must be a positive integer"}
	}
	if opts.Weeks < 0 || opts.Weeks > 2500 {
		return nil, &ValidationError{Message: "weeks must be between 0 and 2500"}
	}
	where := fmt.Sprintf("EMBALSE_ID=%d", res.ID)
	features, err := c.queryTotalPaginated(ctx, where, "fecha DESC", opts.Weeks)
	if err != nil {
		return nil, err
	}
	return normalizeHistoryFeatures(res, features, opts)
}

// CompareYears compares a reservoir's current bulletin week (boletin_num) against the
// same bulletin week in the prior N years (1..35, default 10).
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
	features, err := c.queryTotalPaginated(ctx, where, "boletin_anyo DESC", 0)
	if err != nil {
		return nil, err
	}

	// Deduplicate by year using normalizeHistoryFeatures.
	hist, err := normalizeHistoryFeatures(res, features, HistoryOptions{})
	if err != nil {
		return nil, err
	}

	priorByYear := make(map[int]YearPoint, len(hist.Points))
	for _, pt := range hist.Points {
		if pt.BulletinYear >= minYear && pt.BulletinYear < res.BulletinYear {
			priorByYear[pt.BulletinYear] = YearPoint{
				Year:           pt.BulletinYear,
				Date:           pt.Date,
				BulletinWeek:   pt.BulletinWeek,
				WaterActualHm3: pt.WaterActualHm3,
				WaterTotalHm3:  pt.WaterTotalHm3,
				ReservePercent: pt.ReservePercent,
			}
		}
	}
	prior := make([]YearPoint, 0, len(priorByYear))
	for _, yp := range priorByYear {
		prior = append(prior, yp)
	}
	sort.Slice(prior, func(i, j int) bool { return prior[i].Year > prior[j].Year })
	if len(prior) == 0 {
		return nil, &NotFoundError{Message: fmt.Sprintf("no prior-year week-%d records found for reservoir %d (%s)", res.BulletinWeek, res.ID, res.Name)}
	}

	var sumWater, sumPct float64
	for _, yp := range prior {
		sumWater += yp.WaterActualHm3
		sumPct += yp.ReservePercent
	}
	meanWater, _ := safeRound(sumWater/float64(len(prior)), 2)
	meanPct, _ := safeRound(sumPct/float64(len(prior)), 2)
	vsMeanWater, _ := safeRound(res.WaterActualHm3-meanWater, 2)
	vsMeanPct, _ := safeRound(res.ReservePercent-meanPct, 2)

	cmp := &YearComparison{
		Reservoir:      cloneReservoir(res),
		BulletinWeek:   res.BulletinWeek,
		YearsRequested: years,
		PriorYears:     prior,
		MeanWaterHm3:   &meanWater,
		MeanReservePct: &meanPct,
		VsMeanDeltaHm3: &vsMeanWater,
		VsMeanDeltaPct: &vsMeanPct,
		Source:         sourceMITECO,
	}
	if prev, ok := priorByYear[res.BulletinYear-1]; ok {
		dw, _ := safeRound(res.WaterActualHm3-prev.WaterActualHm3, 2)
		dp, _ := safeRound(res.ReservePercent-prev.ReservePercent, 2)
		cmp.PrevYearDeltaHm3 = &dw
		cmp.PrevYearDeltaPct = &dp
	}
	return cmp, nil
}

func (c *Client) queryTotalPaginated(ctx context.Context, where, orderBy string, targetUniqueWeeks int) ([]rawFeature, error) {
	all := make([]rawFeature, 0, 128)
	offset := 0
	for page := 0; page < maxHistoryPages; page++ {
		params := url.Values{
			"where":          {where},
			"outFields":      {totalOutFields},
			"orderByFields":  {orderBy},
			"returnGeometry": {"false"},
			"f":              {"json"},
		}
		if offset > 0 {
			params.Set("resultOffset", strconv.Itoa(offset))
		}
		// Fetch generous cushion (3x target weeks, min 120) to absorb MITECO duplicate rows cleanly.
		if targetUniqueWeeks > 0 && page == 0 {
			want := targetUniqueWeeks * 3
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
		all = append(all, resp.Features...)
		if !resp.ExceededTransferLimit || len(resp.Features) == 0 {
			break
		}
		if targetUniqueWeeks > 0 && len(all) >= targetUniqueWeeks*3 {
			break
		}
		offset += len(resp.Features)
	}
	return all, nil
}

func (c *Client) queryArcGIS(ctx context.Context, path, routeLabel string, params url.Values) (*rawQueryResponse, error) {
	rawURL := c.baseURL + path + "?" + params.Encode()
	body, err := c.doGet(ctx, rawURL, routeLabel)
	if err != nil {
		return nil, err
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
				return nil, &UpstreamError{Message: sanitizeURLError(err), Err: errRedirectPolicy}
			}
			lastErr = &UpstreamError{Message: fmt.Sprintf("network error calling %s: %s", routeLabel, sanitizeURLError(err))}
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
					if !ok || raDelay > maxRetryAfterSleep || !fitsInDeadline(ctx, raDelay) {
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
			lastErr = &UpstreamError{Message: fmt.Sprintf("failed reading response body (%s): %v", routeLabel, readErr), StatusCode: resp.StatusCode, Err: readErr}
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

func sanitizeURLError(err error) string {
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Err != nil {
		return uerr.Err.Error()
	}
	return err.Error()
}

func parseRetryAfter(val string, now time.Time) (time.Duration, bool) {
	if secs, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(strings.TrimSpace(val)); err == nil {
		d := t.Sub(now)
		if d < 0 {
			d = 0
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
