package gql

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"pombal/internal/core"
	"pombal/internal/httpx"
)

type Client struct {
	HTTP     *httpx.Client
	Endpoint func() (url string, header http.Header, err error)
}

type Error struct {
	Message    string         `json:"message"`
	Extensions map[string]any `json:"extensions,omitempty"`
}

type Errors []Error

func (e Errors) Error() string {
	msgs := make([]string, 0, len(e))
	for _, x := range e {
		msgs = append(msgs, x.Message)
	}
	return "graphql: " + strings.Join(msgs, "; ")
}

func (e Errors) Code() string {
	for _, x := range e {
		if c, ok := x.Extensions["code"].(string); ok {
			return c
		}
	}
	return ""
}

func (e Errors) Unwrap() error {
	code := strings.ToUpper(e.Code())
	if strings.Contains(code, "RATE_LIMIT") {
		return core.ErrRateLimited
	}
	return nil
}

type request struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables,omitempty"`
}

type response struct {
	Data   json.RawMessage `json:"data"`
	Errors Errors          `json:"errors"`
}

func (c *Client) Query(ctx context.Context, query string, vars map[string]any, out any) error {
	url, header, err := c.Endpoint()
	if err != nil {
		return err
	}
	var resp response
	if err := c.HTTP.Do(ctx, httpx.Request{
		Method: http.MethodPost,
		URL:    url,
		Header: header,
		JSON:   request{Query: query, Variables: vars},
	}, &resp); err != nil {
		return err
	}
	if len(resp.Errors) > 0 {
		return resp.Errors
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(resp.Data, out); err != nil {
		return fmt.Errorf("graphql decode: %w", err)
	}
	return nil
}
