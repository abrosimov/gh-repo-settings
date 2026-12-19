package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const graphQLPath = "/graphql"

var ErrGraphQL = errors.New("the GitHub GraphQL API reported errors")

type graphQLRequest[V any] struct {
	Variables *V     `json:"variables"`
	Query     string `json:"query"`
}

type graphQLResponse[D any] struct {
	Data   *D             `json:"data"`
	Errors []graphQLError `json:"errors"`
}

type graphQLError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

// Send encodes body as JSON, sends it to the API path with the method and decodes a 200 or 201 into
// Resp; any other status is a *StatusError.
func Send[Req, Resp any](ctx context.Context, c *Client, method, path, operation string, body *Req) (Resp, error) {
	var target Resp
	payload, err := json.Marshal(body)
	if err != nil {
		return target, fmt.Errorf("encoding the request for %s: %w", operation, err)
	}
	resp, err := c.do(ctx, method, c.baseURL+path, payload)
	if err != nil {
		return target, fmt.Errorf("%s: %w", operation, err)
	}
	if resp.status != http.StatusOK && resp.status != http.StatusCreated {
		return target, fmt.Errorf("%s: %w", operation, resp.statusError())
	}
	if err := json.Unmarshal(resp.payload, &target); err != nil {
		return target, fmt.Errorf("decoding the response to %s: %w", operation, err)
	}
	return target, nil
}

// Delete deletes the resource at the API path; any status other than 204 No Content is a *StatusError.
func Delete(ctx context.Context, c *Client, path, operation string) error {
	resp, err := c.do(ctx, http.MethodDelete, c.baseURL+path, nil)
	if err != nil {
		return fmt.Errorf("%s: %w", operation, err)
	}
	if resp.status != http.StatusNoContent {
		return fmt.Errorf("%s: %w", operation, resp.statusError())
	}
	return nil
}

// GraphQL runs the query with its variables and decodes the data into D. GraphQL reports most failures
// in a 200 response, as errors beside the data; any of them fails the call with ErrGraphQL.
func GraphQL[V, D any](ctx context.Context, c *Client, query string, variables *V, operation string) (D, error) {
	var data D
	resp, err := Send[graphQLRequest[V], graphQLResponse[D]](ctx, c, http.MethodPost, graphQLPath, operation,
		&graphQLRequest[V]{Query: query, Variables: variables})
	if err != nil {
		return data, err
	}
	if len(resp.Errors) > 0 {
		messages := make([]string, 0, len(resp.Errors))
		for _, e := range resp.Errors {
			if e.Type != "" {
				messages = append(messages, e.Type+": "+e.Message)
				continue
			}
			messages = append(messages, e.Message)
		}
		return data, fmt.Errorf("%s: %w: %s", operation, ErrGraphQL, strings.Join(messages, "; "))
	}
	if resp.Data == nil {
		return data, fmt.Errorf("%s: %w: the response carries no data", operation, ErrGraphQL)
	}
	return *resp.Data, nil
}
