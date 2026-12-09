package coord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client is a worker's side of the protocol.
type Client struct {
	base  string
	token string
	name  string
	http  *http.Client
	// retryEvery is how long Join waits before trying a coordinator that
	// is not up yet.
	retryEvery time.Duration
}

// NewClient returns a client for the coordinator at base (http:// or
// https://), for the worker called name.
func NewClient(base, token, name string) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("coordinator address %q: want http://host:port or https://host:port", base)
	}
	if u.User != nil {
		return nil, fmt.Errorf("coordinator address: give the token in %s, not in the address", TokenEnv)
	}
	return &Client{
		base:       strings.TrimRight(u.String(), "/"),
		token:      token,
		name:       name,
		http:       &http.Client{},
		retryEvery: time.Second,
	}, nil
}

// Name is the worker's name.
func (c *Client) Name() string { return c.name }

// Join joins the run and waits until every worker has joined. A
// coordinator that cannot be reached yet is tried again until ctx ends,
// since workers often start before it. A refusal is returned at once, and
// wraps ErrRefused.
func (c *Client) Join(ctx context.Context, req JoinRequest) (JoinResponse, error) {
	req.Name = c.name
	for {
		var resp JoinResponse
		status, err := c.post(ctx, PathJoin, req, &resp)
		switch {
		case err == nil && status == http.StatusOK:
			return resp, nil
		case err == nil:
			msg := resp.Error
			if msg == "" {
				msg = http.StatusText(status)
			}
			return JoinResponse{}, fmt.Errorf("%w: %s", ErrRefused, msg)
		}
		select {
		case <-ctx.Done():
			return JoinResponse{}, fmt.Errorf("could not join the coordinator at %s: %w (last error: %v)", c.base, ctx.Err(), err)
		case <-time.After(c.retryEvery):
		}
	}
}

// Progress sends a snapshot and returns whether to stop.
func (c *Client) Progress(ctx context.Context, result json.RawMessage) (ProgressResponse, error) {
	var resp ProgressResponse
	status, err := c.post(ctx, PathProgress, ProgressRequest{Name: c.name, Result: result}, &resp)
	if err != nil {
		return ProgressResponse{}, err
	}
	if status != http.StatusOK {
		return resp, fmt.Errorf("%w: %s", ErrRefused, firstNonEmpty(resp.Error, http.StatusText(status)))
	}
	return resp, nil
}

// Finish sends the worker's report, or why it has none. It tries a few
// times, since the report is the point of the run.
func (c *Client) Finish(ctx context.Context, result json.RawMessage, errText string) error {
	req := FinishRequest{Name: c.name, Result: result, Error: errText}
	var last error
	for attempt := 0; attempt < 5; attempt++ {
		var body errorBody
		status, err := c.post(ctx, PathFinish, req, &body)
		if err == nil && status == http.StatusOK {
			return nil
		}
		if err == nil {
			return fmt.Errorf("%w: %s", ErrRefused, firstNonEmpty(body.Error, http.StatusText(status)))
		}
		last = err
		select {
		case <-ctx.Done():
			return last
		case <-time.After(c.retryEvery):
		}
	}
	return last
}

// post sends v and decodes the answer into out. err is a transport error;
// a coordinator's refusal is a status other than 200 with err nil.
func (c *Client) post(ctx context.Context, path string, v, out any) (int, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, err
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil && resp.StatusCode == http.StatusOK {
			return 0, fmt.Errorf("reading the coordinator's answer: %w", err)
		}
	}
	return resp.StatusCode, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Refused reports whether err is a coordinator's refusal.
func Refused(err error) bool { return errors.Is(err, ErrRefused) }
