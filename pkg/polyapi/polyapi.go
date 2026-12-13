package polyapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/time/rate"
)

type Polyapi struct {
	BaseDataURL  string
	BaseGammaURL string
	HTTPClient   *http.Client

	// Data API limiters
	dataGeneralLimiter         *rate.Limiter // 1000 / 10s = 100 rps
	dataClosedPositionsLimiter *rate.Limiter // 150 / 10s = 15 rps

	// Gamma API limiters
	gammaGeneralLimiter *rate.Limiter // 4000 / 10s = 400 rps
	gammaMarketsLimiter *rate.Limiter // 300 / 10s = 30 rps
}

func NewPolyapi() *Polyapi {
	return &Polyapi{
		BaseDataURL:  "https://data-api.polymarket.com",
		BaseGammaURL: "https://gamma-api.polymarket.com",
		HTTPClient:   http.DefaultClient,

		// General API limit is 15,000 req / 10s
		// But we likely wont hit that because of our calling patterns
		// We may need to add this in the future if we get throttled.

		// Data API
		// General: 1,000 req / 10s
		dataGeneralLimiter: rate.NewLimiter(rate.Limit(90), 100),

		// /closed-positions: 150 req / 10s
		dataClosedPositionsLimiter: rate.NewLimiter(rate.Limit(13), 20),

		// Gamma API
		// General: 4,000 req / 10s
		gammaGeneralLimiter: rate.NewLimiter(rate.Limit(350), 500),

		// /markets: 300 req / 10s
		gammaMarketsLimiter: rate.NewLimiter(rate.Limit(25), 50),
	}
}

// --------------------
// Internal helpers
// --------------------

func (c *Polyapi) doRequest(
	ctx context.Context,
	req *http.Request,
) (*http.Response, error) {

	limiters := c.limitersFor(req)

	for _, l := range limiters {
		if err := l.Wait(ctx); err != nil {
			return nil, err
		}
	}

	return c.HTTPClient.Do(req)
}

func (c *Polyapi) limitersFor(req *http.Request) []*rate.Limiter {
	host := req.URL.Host
	path := req.URL.Path

	if strings.Contains(host, "data-api") {
		if strings.HasSuffix(path, "/closed-positions") {
			return []*rate.Limiter{
				c.dataClosedPositionsLimiter,
				c.dataGeneralLimiter,
			}
		}
		return []*rate.Limiter{
			c.dataGeneralLimiter,
		}
	}

	if strings.Contains(host, "gamma-api") {
		if strings.HasSuffix(path, "/markets") {
			return []*rate.Limiter{
				c.gammaMarketsLimiter,
				c.gammaGeneralLimiter,
			}
		}
		return []*rate.Limiter{
			c.gammaGeneralLimiter,
		}
	}

	return nil
}

// handleError tries to parse API error response, otherwise returns generic error with status code
func (c *Polyapi) handleError(resp *http.Response) error {
	var apiErr PolyError
	if err := json.NewDecoder(resp.Body).Decode(&apiErr); err == nil && apiErr.Error() != "" {
		apiErr.StatusCode = resp.StatusCode
		return &apiErr
	}

	apiErr.StatusCode = resp.StatusCode
	apiErr.Err = ""
	return &apiErr
}

// --------------------
// API methods
// --------------------

// https://docs.polymarket.com/api-reference/core/get-top-holders-for-markets?playground=open
func (c *Polyapi) GetTopHolders(ctx context.Context, market string) (*[]TokenHolderGroup, error) {
	u, err := url.Parse(c.BaseDataURL + "/v2/holders")
	if err != nil {
		return nil, err
	}

	q := u.Query()
	q.Set("limit", "30")
	q.Set("minBalance", "1")
	q.Set("market", market)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}

	resp, err := c.doRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, c.handleError(resp)
	}

	var tokenHolders []TokenHolderGroup
	if err := json.NewDecoder(resp.Body).Decode(&tokenHolders); err != nil {
		return nil, err
	}

	return &tokenHolders, nil
}

// https://gamma-api.polymarket.com/markets/slug/will-the-steam-machine-cost-700-or-more-at-release
func (c *Polyapi) GetMarketBySlug(ctx context.Context, slug string) (*Market, error) {
	u, err := url.Parse(c.BaseGammaURL + "/markets/slug/" + slug)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}

	resp, err := c.doRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, c.handleError(resp)
	}

	var market Market
	if err := json.NewDecoder(resp.Body).Decode(&market); err != nil {
		return nil, err
	}

	return &market, nil
}

// https://docs.polymarket.com/api-reference/wallet/list-positions-for-a-user-or-market
func (c *Polyapi) GetClosedPositions(
	ctx context.Context,
	user string,
	limit int,
	cursor string,
) ([]ClosedPosition, string, error) {
	u, err := url.Parse(c.BaseDataURL + "/v2/positions")
	if err != nil {
		return nil, "", err
	}

	q := u.Query()
	q.Set("status", "CLOSED")
	q.Set("user", user)
	q.Set("limit", strconv.Itoa(limit))
	q.Set("sort_by", "TIMESTAMP")
	q.Set("sort_direction", "DESC")

	if cursor != "" {
		q.Set("cursor", cursor)
	}

	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}

	resp, err := c.doRequest(ctx, req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, "", c.handleError(resp)
	}

	var result struct {
		Data       []ClosedPosition `json:"data"`
		Pagination struct {
			HasMore    bool   `json:"has_more"`
			NextCursor string `json:"next_cursor"`
		} `json:"pagination"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, "", err
	}

	return result.Data, result.Pagination.NextCursor, nil
}

// Auto-pagination
func (c *Polyapi) GetAllClosedPositions(
	ctx context.Context,
	user string,
	maxPositions int,
) ([]ClosedPosition, error) {
	const limit = 50

	var (
		allPositions []ClosedPosition
		cursor       string
	)

	for {
		positions, nextCursor, err := c.GetClosedPositions(
			ctx,
			user,
			limit,
			cursor,
		)
		if err != nil {
			return nil, err
		}

		allPositions = append(allPositions, positions...)

		// Stop if we've reached the requested maximum.
		if maxPositions > 0 && len(allPositions) >= maxPositions {
			allPositions = allPositions[:maxPositions]
			break
		}

		// No more pages.
		if nextCursor == "" || len(positions) == 0 {
			break
		}

		cursor = nextCursor
	}

	return allPositions, nil
}
