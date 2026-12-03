package pricing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"time"
)

// DefaultBaseURL is the fixed location of the models.dev v2 data.
const DefaultBaseURL = "https://models.dev/experimental/v2.0"

const (
	// fetchTimeout bounds one HTTP request.
	fetchTimeout = 15 * time.Second
	// maxResponseBytes caps one downloaded document.
	maxResponseBytes = 20 << 20
)

// Error codes reported by failed fetches. They are stable, carry no remote
// content, and are safe to expose through the API.
const (
	// ErrCodeNetwork means the request could not be completed.
	ErrCodeNetwork = "network"
	// ErrCodeHTTPStatus means the server answered with an unexpected status.
	ErrCodeHTTPStatus = "http_status"
	// ErrCodeTooLarge means a response exceeded the size cap.
	ErrCodeTooLarge = "too_large"
	// ErrCodeInvalidData means a response could not be parsed or validated.
	ErrCodeInvalidData = "invalid_data"
)

// FetchError is a failed download or validation with a stable code.
type FetchError struct {
	// Code is one of the ErrCode constants.
	Code string
	// Err is the underlying error.
	Err error
}

// Error implements error.
func (e *FetchError) Error() string { return "pricing fetch " + e.Code + ": " + e.Err.Error() }

// Unwrap returns the underlying error.
func (e *FetchError) Unwrap() error { return e.Err }

// ErrorCode returns the code of a FetchError in err's chain, or
// ErrCodeNetwork when err carries none.
func ErrorCode(err error) string {
	var fe *FetchError
	if errors.As(err, &fe) {
		return fe.Code
	}
	return ErrCodeNetwork
}

// Client downloads models.dev data from one fixed base URL. No information
// about the calling instance is sent besides the User-Agent.
type Client struct {
	http      *http.Client
	baseURL   string
	userAgent string
}

// NewClient returns a Client for baseURL (DefaultBaseURL when empty). The
// optional hc replaces the default HTTP client, which has a 15 second timeout
// and refuses redirects to other hosts.
func NewClient(baseURL, userAgent string, hc *http.Client) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	if hc == nil {
		hc = &http.Client{
			Timeout: fetchTimeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 3 {
					return errors.New("too many redirects")
				}
				if req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme {
					return errors.New("redirect to another host refused")
				}
				return nil
			},
		}
	}
	return &Client{http: hc, baseURL: baseURL, userAgent: userAgent}
}

// get downloads path. notModified is true for a 304 answer.
func (c *Client) get(ctx context.Context, path, etag string) (body []byte, newETag string, notModified bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, "", false, &FetchError{Code: ErrCodeNetwork, Err: err}
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", false, &FetchError{Code: ErrCodeNetwork, Err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && etag != "" {
		return nil, etag, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", false, &FetchError{Code: ErrCodeHTTPStatus, Err: fmt.Errorf("status %d", resp.StatusCode)}
	}
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, "", false, &FetchError{Code: ErrCodeNetwork, Err: err}
	}
	if len(body) > maxResponseBytes {
		return nil, "", false, &FetchError{Code: ErrCodeTooLarge, Err: errors.New("response too large")}
	}
	return body, resp.Header.Get("ETag"), false, nil
}

// fetchIndex downloads the provider hashes of the v2 index.
func (c *Client) fetchIndex(ctx context.Context, etag string) (hashes map[string]string, newETag string, notModified bool, err error) {
	body, newETag, notModified, err := c.get(ctx, "/index.json", etag)
	if err != nil || notModified {
		return nil, newETag, notModified, err
	}
	var idx struct {
		Providers map[string]struct {
			Hash string `json:"hash"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(body, &idx); err != nil {
		return nil, "", false, &FetchError{Code: ErrCodeInvalidData, Err: err}
	}
	hashes = make(map[string]string, len(idx.Providers))
	for id, p := range idx.Providers {
		hashes[id] = p.Hash
	}
	return hashes, newETag, false, nil
}

// fetchShard downloads and reduces one provider file.
func (c *Client) fetchShard(ctx context.Context, id string) (map[string]Entry, error) {
	body, _, _, err := c.get(ctx, "/providers/"+id+".json", "")
	if err != nil {
		return nil, err
	}
	entries, err := ReduceShard(body)
	if err != nil {
		return nil, &FetchError{Code: ErrCodeInvalidData, Err: err}
	}
	if len(entries) == 0 {
		return nil, &FetchError{Code: ErrCodeInvalidData, Err: errors.New("provider has no priced models")}
	}
	return entries, nil
}

// Build downloads the catalog providers. Providers whose index hash equals the
// hash recorded in prev are taken from prev instead of being downloaded again;
// prev may be nil. indexETag is the ETag returned by the previous call. It
// returns a nil catalog when nothing changed. The result is validated.
func (c *Client) Build(ctx context.Context, prev *Catalog, indexETag string, now time.Time) (cat *Catalog, newETag string, err error) {
	hashes, newETag, notModified, err := c.fetchIndex(ctx, indexETag)
	if err != nil {
		return nil, "", err
	}
	if notModified && prev != nil {
		return nil, newETag, nil
	}

	vls := make([]string, 0, len(providerSources))
	for vl := range providerSources {
		vls = append(vls, vl)
	}
	sort.Strings(vls)

	providers := make(map[string]map[string]Entry, len(vls))
	// The index is read before the shards, so a shard may be newer than the
	// hash recorded for it. The next run sees the newer hash and downloads the
	// shard again, so a concurrent upstream change is picked up then.
	// used records a hash only for providers whose entries were downloaded in
	// this run, or reused from prev because prev recorded the same hash.
	used := make(map[string]string, len(vls))
	changed := prev == nil
	for _, vl := range vls {
		src := providerSources[vl]
		hash, ok := hashes[src]
		if !ok || hash == "" {
			return nil, "", &FetchError{Code: ErrCodeInvalidData, Err: fmt.Errorf("provider %s missing from index", src)}
		}
		if prev != nil && prev.Hashes[src] == hash && len(prev.Providers[vl]) > 0 {
			providers[vl] = prev.Providers[vl]
			used[src] = hash
			continue
		}
		entries, err := c.fetchShard(ctx, src)
		if err != nil {
			return nil, "", err
		}
		providers[vl] = entries
		used[src] = hash
		changed = true
	}
	if !changed {
		return nil, newETag, nil
	}
	cat, err = New(now, used, providers)
	if err != nil {
		return nil, "", &FetchError{Code: ErrCodeInvalidData, Err: err}
	}
	return cat, newETag, nil
}
