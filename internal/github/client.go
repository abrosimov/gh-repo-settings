// Package github calls the GitHub REST and GraphQL APIs for the commands of this repository: it retries
// a request that fails with 502, 503, 504 or a network error, bounds each response, follows next page
// links only on the API's own host, and names the token permission a refused request needs.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	APIURL = "https://api.github.com"

	pageSize     = "100"
	queryPerPage = "per_page"
	querySort    = "sort"

	accessRead  = "read"
	accessWrite = "write"

	maxAttempts       = 3
	maxResponseBytes  = 32 << 20
	maxErrorBodyBytes = 512
)

var (
	ErrStatus           = errors.New("unexpected GitHub API status")
	ErrResponseTooLarge = errors.New("GitHub API response exceeds the size limit")
	ErrBrokenPagination = errors.New("GitHub reported a next page link that cannot be followed")
	ErrPermission       = errors.New("GitHub refused the request: the token may lack a permission")
)

// Backoff returns how long to wait before the given retry, counted from 1.
type Backoff func(retry int) time.Duration

type Client struct {
	httpClient *http.Client
	backoff    Backoff
	baseURL    string
	token      string
}

// StatusError is a response other than 200 OK; it matches ErrStatus.
type StatusError struct {
	Header http.Header
	Body   string
	Status int
}

type response struct {
	header  http.Header
	payload []byte
	status  int
}

func DefaultBackoff(retry int) time.Duration {
	return time.Duration(retry) * time.Second
}

func NewClient(httpClient *http.Client, baseURL, token string, backoff Backoff) *Client {
	if backoff == nil {
		backoff = DefaultBackoff
	}
	return &Client{httpClient: httpClient, backoff: backoff, baseURL: strings.TrimSuffix(baseURL, "/"), token: token}
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s: %d %s", ErrStatus, e.Status, e.Body)
}

func (e *StatusError) Is(target error) bool {
	return target == ErrStatus
}

// PermissionDenied tells a refusal GitHub gives a token without the permission (403, or 404 for a
// private resource) from a 403 that only means the rate limit is spent.
func (e *StatusError) PermissionDenied() bool {
	switch e.Status {
	case http.StatusNotFound:
		return true
	case http.StatusForbidden:
		return e.Header.Get("X-RateLimit-Remaining") != "0" && e.Header.Get("Retry-After") == ""
	default:
		return false
	}
}

// RequirePermission turns a refusal into ErrPermission naming the permission, given as in GitHub's
// settings ("Actions"), that the token needs to read the resource.
func RequirePermission(err error, permission string) error {
	return requireAccess(err, permission, accessRead)
}

// RequireWritePermission is RequirePermission for a request that changes the resource.
func RequireWritePermission(err error, permission string) error {
	return requireAccess(err, permission, accessWrite)
}

func requireAccess(err error, permission, access string) error {
	if statusErr, ok := errors.AsType[*StatusError](err); ok && statusErr.PermissionDenied() {
		return fmt.Errorf("%w (%s: %s): %w", ErrPermission, permission, access, err)
	}
	return err
}

// StatusOf returns the status of a *StatusError in err's chain, or 0 when there is none.
func StatusOf(err error) int {
	if statusErr, ok := errors.AsType[*StatusError](err); ok {
		return statusErr.Status
	}
	return 0
}

func RepositoryPath(owner, name string) string {
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

// EscapeRef escapes each segment of a branch or tag name and keeps the slashes between them.
func EscapeRef(ref string) string {
	segments := strings.Split(ref, "/")
	for i := range segments {
		segments[i] = url.PathEscape(segments[i])
	}
	return strings.Join(segments, "/")
}

// Get reads the API path and decodes a 200 OK into T; any other status is a *StatusError.
func Get[T any](ctx context.Context, c *Client, path, operation string) (T, error) {
	var target T
	resp, err := c.get(ctx, c.baseURL+path)
	if err != nil {
		return target, fmt.Errorf("%s: %w", operation, err)
	}
	if err := decode(resp, operation, "the response to "+operation, &target); err != nil {
		return target, err
	}
	return target, nil
}

// Pages reads the API path page by page, each page decoded into T, until GitHub reports no next page,
// an error is yielded, or the caller stops. Items names what is listed, as in "repositories of abrosimov".
func Pages[T any](ctx context.Context, c *Client, path, items string) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		for pageURL := c.baseURL + path; pageURL != ""; {
			page, next, err := readPage[T](ctx, c, pageURL, items)
			if err != nil {
				yield(page, err)
				return
			}
			if !yield(page, nil) {
				return
			}
			pageURL = next
		}
	}
}

// List reads every page of an API path that answers with a JSON array.
func List[T any](ctx context.Context, c *Client, path, items string) ([]T, error) {
	var listed []T
	for page, err := range Pages[[]T](ctx, c, path, items) {
		if err != nil {
			return nil, err
		}
		listed = append(listed, page...)
	}
	return listed, nil
}

func readPage[T any](ctx context.Context, c *Client, pageURL, items string) (page T, next string, err error) {
	operation := "listing " + items
	resp, err := c.get(ctx, pageURL)
	if err != nil {
		return page, "", fmt.Errorf("%s: %w", operation, err)
	}
	if err = decode(resp, operation, items, &page); err != nil {
		return page, "", err
	}
	if next, err = c.nextPage(resp.header); err != nil {
		return page, "", fmt.Errorf("%s: %w", operation, err)
	}
	return page, next, nil
}

func decode[T any](resp *response, operation, decoded string, target *T) error {
	if resp.status != http.StatusOK {
		return fmt.Errorf("%s: %w", operation, resp.statusError())
	}
	if err := json.Unmarshal(resp.payload, target); err != nil {
		return fmt.Errorf("decoding %s: %w", decoded, err)
	}
	return nil
}

func (r *response) statusError() *StatusError {
	return &StatusError{Header: r.header, Body: errorExcerpt(r.payload), Status: r.status}
}

// Every request carries the token, so a next link is followed only on the API's own host.
func (c *Client) nextPage(header http.Header) (string, error) {
	for link := range strings.SplitSeq(header.Get("Link"), ",") {
		target, params, found := strings.Cut(strings.TrimSpace(link), ";")
		if !found || !hasNextRelation(params) {
			continue
		}
		next := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(target), "<"), ">")
		nextURL, err := url.Parse(next)
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrBrokenPagination, err)
		}
		base, err := url.Parse(c.baseURL)
		if err != nil {
			return "", fmt.Errorf("parsing the GitHub API URL: %w", err)
		}
		if nextURL.Scheme != base.Scheme || nextURL.Host != base.Host {
			return "", fmt.Errorf("%w: %s", ErrBrokenPagination, next)
		}
		return next, nil
	}
	return "", nil
}

func hasNextRelation(params string) bool {
	for param := range strings.SplitSeq(params, ";") {
		if strings.TrimSpace(param) == `rel="next"` {
			return true
		}
	}
	return false
}

func (c *Client) get(ctx context.Context, requestURL string) (*response, error) {
	return c.do(ctx, http.MethodGet, requestURL, nil)
}

// do sends the request, retrying as the package describes. A write is retried too: every write this
// package makes either repeats harmlessly or is refused by GitHub once its first attempt has landed.
func (c *Client) do(ctx context.Context, method, requestURL string, body []byte) (*response, error) {
	for attempt := 1; ; attempt++ {
		req, err := c.newRequest(ctx, method, requestURL, body)
		if err != nil {
			return nil, err
		}
		resp, sendErr := c.send(req)
		if attempt == maxAttempts || !retryable(ctx, resp, sendErr) {
			return resp, sendErr
		}
		if waitErr := wait(ctx, c.backoff(attempt)); waitErr != nil {
			return nil, fmt.Errorf("waiting to retry the GitHub API: %w", waitErr)
		}
	}
}

func (c *Client) newRequest(ctx context.Context, method, requestURL string, body []byte) (*http.Request, error) {
	var reader io.Reader = http.NoBody
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, requestURL, reader)
	if err != nil {
		return nil, fmt.Errorf("building the GitHub API request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func retryable(ctx context.Context, resp *response, err error) bool {
	if err != nil {
		return ctx.Err() == nil && !errors.Is(err, ErrResponseTooLarge)
	}
	switch resp.status {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func wait(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *Client) send(req *http.Request) (resp *response, err error) {
	httpResp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("calling the GitHub API: %w", err)
	}
	defer func() {
		if closeErr := httpResp.Body.Close(); closeErr != nil {
			resp, err = nil, errors.Join(err, fmt.Errorf("closing the GitHub API response: %w", closeErr))
		}
	}()
	payload, err := io.ReadAll(io.LimitReader(httpResp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading the GitHub API response: %w", err)
	}
	if len(payload) > maxResponseBytes {
		return nil, ErrResponseTooLarge
	}
	return &response{header: httpResp.Header, payload: payload, status: httpResp.StatusCode}, nil
}

func errorExcerpt(payload []byte) string {
	text := strings.TrimSpace(string(payload))
	if len(text) > maxErrorBodyBytes {
		return text[:maxErrorBodyBytes] + "…"
	}
	return text
}
