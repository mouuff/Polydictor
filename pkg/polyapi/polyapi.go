package polyapi

import (
	"context"
	"encoding/json"
	"fmt"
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
	dataGeneralLimiter         *rate.Limiter
	dataClosedPositionsLimiter *rate.Limiter

	// Gamma API limiters
	gammaGeneralLimiter *rate.Limiter
	gammaMarketsLimiter *rate.Limiter
}

func NewPolyapi() *Polyapi {
	return &Polyapi{
		BaseDataURL:  "https://data-api.polymarket.com",
		BaseGammaURL: "https://gamma-api.polymarket.com",
		HTTPClient:   http.DefaultClient,

		// Data API
		dataGeneralLimiter:         rate.NewLimiter(rate.Limit(90), 100),
		dataClosedPositionsLimiter: rate.NewLimiter(rate.Limit(13), 20),

		// Gamma API
		gammaGeneralLimiter: rate.NewLimiter(rate.Limit(350), 500),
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
	for _, l := range c.limitersFor(req) {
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
		if path == "/v2/positions" &&
			req.URL.Query().Get("status") == "CLOSED" {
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
		if strings.HasPrefix(path, "/markets") {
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

// handleError tries to parse API error response.
func (c *Polyapi) handleError(resp *http.Response) error {
	var apiErr PolyError

	if err := json.NewDecoder(resp.Body).Decode(&apiErr); err == nil &&
		apiErr.Error() != "" {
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

// https://docs.polymarket.com/api-reference/markets/get-top-holders-for-markets
// conditionID is a Polymarket condition ID, NOT a market slug or token ID.
func (c *Polyapi) GetTopHolders(
	ctx context.Context,
	conditionID string,
) (*[]TokenHolderGroup, error) {
	u, err := url.Parse(c.BaseDataURL + "/v2/holders")
	if err != nil {
		return nil, err
	}

	q := u.Query()
	q.Set("limit", "30")
	q.Set("min_balance", "1")
	q.Set("condition", conditionID)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		u.String(),
		nil,
	)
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

	var result struct {
		Data []TokenHolderGroup `json:"data"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, err
	}

	return &result.Data, nil
}

// Convenience method: resolve slug through Gamma before querying holders.
func (c *Polyapi) GetTopHoldersBySlug(
	ctx context.Context,
	slug string,
) (*[]TokenHolderGroup, error) {
	market, err := c.GetMarketBySlug(ctx, slug)
	if err != nil {
		return nil, err
	}

	return c.GetTopHolders(ctx, market.ConditionId)
}

// https://gamma-api.polymarket.com/markets/slug/{slug}
func (c *Polyapi) GetMarketBySlug(
	ctx context.Context,
	slug string,
) (*Market, error) {
	u, err := url.Parse(c.BaseGammaURL + "/markets/slug/" + url.PathEscape(slug))
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		u.String(),
		nil,
	)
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
	if user == "" {
		return nil, "", fmt.Errorf("user is required")
	}

	if limit <= 0 {
		return nil, "", fmt.Errorf("limit must be greater than zero")
	}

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

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodGet,
		u.String(),
		nil,
	)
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

	nextCursor := result.Pagination.NextCursor
	if !result.Pagination.HasMore {
		nextCursor = ""
	}

	return result.Data, nextCursor, nil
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

		// Respect the exact maximum.
		if maxPositions > 0 && len(allPositions) >= maxPositions {
			allPositions = allPositions[:maxPositions]
			break
		}

		if nextCursor == "" {
			break
		}

		// Protect against a broken API response returning the same cursor.
		if nextCursor == cursor {
			return nil, fmt.Errorf(
				"pagination cursor did not advance: %s",
				cursor,
			)
		}

		cursor = nextCursor
	}

	return allPositions, nil
}
