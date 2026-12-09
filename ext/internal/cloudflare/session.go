package cloudflare

// Sending through the caller's session.
//
// The session stays the caller's: a run only sends through it, so the cookies
// Cloudflare issues land in it.

import (
	"bytes"
	"context"
	"strings"
	"time"

	"github.com/EZXLabs/lkrequest-go/lkrequest"
)

// requestTimeout bounds each browser-side request.
const requestTimeout = 30 * time.Second

// Reply is what a browser-side request brought back.
type Reply struct {
	// Status is the HTTP status code.
	Status int
	// headers holds the response headers by lowercase name, keeping the first
	// of repeated ones.
	headers map[string]string
	// Body is the response body, already decompressed.
	Body []byte
}

// Text is the body as text, with invalid UTF-8 replaced.
func (r Reply) Text() string {
	return strings.ToValidUTF8(string(r.Body), "\uFFFD")
}

// Header returns one response header by lowercase name, and whether it was
// sent.
func (r Reply) Header(name string) (string, bool) {
	value, sent := r.headers[name]
	return value, sent
}

// RequestError is a browser-side request that failed: which one, and what
// lkrequest reported.
type RequestError struct {
	// Method is the request method.
	Method string
	// URL is the address requested.
	URL string
	// Err is the lkrequest error.
	Err error
}

func (e *RequestError) Error() string { return e.Method + " " + e.URL + ": " + e.Err.Error() }

// Unwrap returns the lkrequest error.
func (e *RequestError) Unwrap() error { return e.Err }

// Get sends a GET through session. The status is not checked; the flow reads it
// itself.
func Get(ctx context.Context, session *lkrequest.Session, address string, headers []Header) (Reply, error) {
	return send(ctx, session.Get(address), "GET", address, headers)
}

// Post sends a POST with a text body through session. The status is not
// checked.
func Post(
	ctx context.Context, session *lkrequest.Session, address string, headers []Header, body string,
) (Reply, error) {
	return send(ctx, session.Post(address).SetBodyBytes([]byte(body)), "POST", address, headers)
}

// send adds the headers, has them sent in the listed order, sends the request
// within the time limit and copies its response out.
//
// A Chrome preset's header order outranks the order headers are added in, and
// would move every header it does not know (`cf-chl`, the full client hints)
// behind the ones it does. Setting the list as the request's own header order
// keeps the reference flow's order; anything the list leaves out, such as an
// automatic content length, follows it.
func send(
	ctx context.Context, request *lkrequest.Request, method, address string, headers []Header,
) (Reply, error) {
	for _, header := range headers {
		request = request.AddHeader(header.Name, header.Value)
	}
	for _, header := range headers {
		request = request.AddHeaderOrder(header.Name)
	}
	response, err := request.SetTimeout(uint64(requestTimeout.Milliseconds())).SendWithContext(ctx)
	if err != nil {
		return Reply{}, &RequestError{Method: method, URL: address, Err: err}
	}
	defer response.Close()

	received := make(map[string]string, response.HeaderCount())
	for index := range response.HeaderCount() {
		name, value := response.HeaderAt(index)
		name = strings.ToLower(name)
		if _, seen := received[name]; !seen && name != "" {
			received[name] = value
		}
	}
	return Reply{
		Status:  response.StatusCode(),
		headers: received,
		// The body lives in lkrequest's memory until Close.
		Body: bytes.Clone(response.Body()),
	}, nil
}

// Cookies returns the cookies session holds for address, keeping the first of
// repeated names.
func Cookies(session *lkrequest.Session, address string) (map[string]string, error) {
	cookies, err := session.GetCookies(address)
	if err != nil {
		return nil, err
	}
	held := make(map[string]string, len(cookies))
	for _, cookie := range cookies {
		if _, seen := held[cookie.Name]; !seen {
			held[cookie.Name] = cookie.Value
		}
	}
	return held, nil
}
