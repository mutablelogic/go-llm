package httpclient

import (
	"context"
	"net/http"
	"net/url"

	// Packages
	llm "github.com/mutablelogic/go-llm"
)

////////////////////////////////////////////////////////////////////////////////
// TYPES

// queryTransport adds the query of a request's context to its URL, as it's
// sent, so what's asked for, such as where someone is, isn't in the URL which
// is logged, traced, or in an error
type queryTransport struct {
	http.RoundTripper
}

// queryKey is the key of a request's query, in its context
type queryKey struct{}

////////////////////////////////////////////////////////////////////////////////
// GLOBALS

// hiddenType is the type of a response which succeeds, which isn't logged
const hiddenType = "application/octet-stream"

////////////////////////////////////////////////////////////////////////////////
// LIFECYCLE

func newQueryTransport(parent http.RoundTripper) http.RoundTripper {
	if parent == nil {
		parent = http.DefaultTransport
	}
	return &queryTransport{RoundTripper: parent}
}

////////////////////////////////////////////////////////////////////////////////
// PUBLIC METHODS

// RoundTrip sends a copy of the request, with its query, and returns the
// response, with the request, rather than its copy. A redirect isn't followed,
// as its location would have the query, and can be another server's, and
// its location is only in the error when it can be read, without its query.
// A response which succeeds has a type which isn't JSON, so a transport
// which logs responses, outside this one, doesn't log what's in it, such as
// an address, and the client decodes it.
func (t *queryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	query, ok := req.Context().Value(queryKey{}).(url.Values)
	if !ok {
		return t.RoundTripper.RoundTrip(req)
	}
	clone := req.Clone(req.Context())
	clone.URL.RawQuery = query.Encode()
	resp, err := t.RoundTripper.RoundTrip(clone)
	if err != nil {
		return nil, err
	}
	resp.Request = req
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode <= 399:
		resp.Body.Close()
		if location, err := resp.Location(); err == nil {
			return nil, llm.ErrServiceUnavailable.Withf("the server redirects to %s://%s%s, so use its endpoint", location.Scheme, location.Host, location.EscapedPath())
		}
		return nil, llm.ErrServiceUnavailable.With("the server redirects, so use its endpoint")
	case resp.StatusCode >= 200 && resp.StatusCode <= 299:
		resp.Header = resp.Header.Clone()
		resp.Header.Set("Content-Type", hiddenType)
	}
	return resp, nil
}

////////////////////////////////////////////////////////////////////////////////
// PRIVATE FUNCTIONS

// withQuery returns the context of a request with the query
func withQuery(ctx context.Context, query url.Values) context.Context {
	return context.WithValue(ctx, queryKey{}, query)
}
