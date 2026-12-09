package control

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

// ErrRefused wraps a worker's refusal: it answered, and said no. A worker
// that could not be reached is not a refusal.
var ErrRefused = errors.New("refused by the worker")

// Refused reports whether err is a worker's refusal.
func Refused(err error) bool { return errors.Is(err, ErrRefused) }

// Client is a controller's side of the protocol, for one worker.
type Client struct {
	base  string
	token string
	http  *http.Client
}

// NewClient returns a client for the worker at base (http:// or https://).
func NewClient(base, token string) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("worker address %q: want http://host:port or https://host:port", base)
	}
	if u.User != nil {
		return nil, fmt.Errorf("worker address: give the token in %s, not in the address", TokenEnv)
	}
	return &Client{
		base:  strings.TrimRight(u.String(), "/"),
		token: token,
		http:  &http.Client{Timeout: 10 * time.Second},
	}, nil
}

// Addr is the worker's address.
func (c *Client) Addr() string { return c.base }

// Status asks for the worker's state.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var st Status
	err := c.do(ctx, http.MethodGet, PathStatus, nil, &st)
	return st, err
}

// Start tells the worker when to start. It returns the time the worker
// will use, which differs from at when the worker had already started.
func (c *Client) Start(ctx context.Context, at time.Time) (time.Time, error) {
	var resp StartRequest
	err := c.do(ctx, http.MethodPost, PathStart, StartRequest{StartAt: at}, &resp)
	return resp.StartAt, err
}

// Stop tells the worker to stop and send its report.
func (c *Client) Stop(ctx context.Context, reason string, failed bool) error {
	return c.do(ctx, http.MethodPost, PathStop, StopRequest{Reason: reason, Failed: failed}, &struct{}{})
}

// Report reads the worker's report. ready is false while the worker is
// still running.
func (c *Client) Report(ctx context.Context) (resp ReportResponse, ready bool, err error) {
	err = c.do(ctx, http.MethodGet, PathReport, nil, &resp)
	if errors.Is(err, errTooEarly) {
		return resp, false, nil
	}
	return resp, err == nil, err
}

// Release lets the worker exit.
func (c *Client) Release(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, PathRelease, struct{}{}, &struct{}{})
}

var errTooEarly = errors.New("too early")

// do sends one request. A transport error is returned as is; a status other
// than 200 is a refusal, wrapping ErrRefused.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusTooEarly {
		return errTooEarly
	}
	if resp.StatusCode != http.StatusOK {
		var eb errorBody
		_ = json.Unmarshal(data, &eb)
		msg := eb.Error
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return fmt.Errorf("%w: %s", ErrRefused, msg)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("reading the worker's answer: %w", err)
	}
	return nil
}
