package cloudflare

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/EZXLabs/lkrequest-go/lkrequest"
)

// testSession is a session the way a caller builds one: a Chrome 157
// fingerprint, the given proxy, and redirects off.
func testSession(t *testing.T, proxy string) *lkrequest.Session {
	t.Helper()
	client, err := lkrequest.NewClientBuilder().SetPreset("chrome_157").Build()
	if err != nil {
		t.Fatalf("building the lkrequest client: %v", err)
	}
	t.Cleanup(client.Close)
	builder := lkrequest.NewSessionBuilder(client).DisableRedirects()
	if proxy != "" {
		builder = builder.SetProxy(proxy)
	}
	session, err := builder.Build()
	if err != nil {
		t.Fatalf("building the session: %v", err)
	}
	t.Cleanup(session.Close)
	return session
}

// closedPort returns a local port nothing listens on: one that was free a
// moment ago.
func closedPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func TestAFailedRequestNamesItselfAndKeepsItsCause(t *testing.T) {
	address := fmt.Sprintf("http://127.0.0.1:%d/", closedPort(t))

	_, err := Get(t.Context(), testSession(t, ""), address, nil)
	var failure *RequestError
	if !errors.As(err, &failure) || failure.Method != "GET" || failure.URL != address {
		t.Fatalf("want a RequestError for GET %s, got %v", address, err)
	}
	if !strings.Contains(err.Error(), "GET "+address+": ") {
		t.Errorf("the message must name the request, got %q", err)
	}
	var cause *lkrequest.LkError
	if !errors.As(err, &cause) {
		t.Errorf("the lkrequest error must stay reachable, got %#v", err)
	}
}

func TestAFailedRequestNeverShowsTheProxyPassword(t *testing.T) {
	port := closedPort(t)
	session := testSession(t, fmt.Sprintf("http://user:secret@127.0.0.1:%d", port))

	_, err := Get(t.Context(), session, fmt.Sprintf("http://127.0.0.1:%d/", port), nil)
	if err == nil {
		t.Fatal("a request through a closed proxy port succeeded")
	}
	chain := ""
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		chain += fmt.Sprintf(" %v %+v", cause, cause)
	}
	if strings.Contains(chain, "secret") {
		t.Errorf("the proxy password leaked: %s", chain)
	}
}

// echoServer starts a local server that answers each request with the head it
// received, setting a cookie so the jar has one to send afterwards. It returns
// the address to send to.
func echoServer(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go echo(connection)
		}
	}()
	return "http://" + listener.Addr().String() + "/"
}

// echo answers one request with its head as the body.
func echo(connection net.Conn) {
	defer connection.Close()
	reader := bufio.NewReader(connection)
	var head []string
	length := 0
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if name, value, found := strings.Cut(line, ":"); found && strings.EqualFold(name, "content-length") {
			length, _ = strconv.Atoi(strings.TrimSpace(value))
		}
		head = append(head, line)
	}
	// Read the whole body first: closing with unread bytes resets the
	// connection before the client sees the answer.
	_, _ = io.CopyN(io.Discard, reader, int64(length))
	text := strings.Join(head, "\n")
	_, _ = fmt.Fprintf(connection,
		"HTTP/1.1 200 OK\r\ncontent-length: %d\r\nset-cookie: echo=1; Path=/\r\nconnection: close\r\n\r\n%s",
		len(text), text)
}

// arrived returns the headers an echoed request arrived with, in arrival
// order, by lowercase name.
func arrived(reply Reply) []Header {
	var headers []Header
	lines := strings.Split(reply.Text(), "\n")
	for _, line := range lines[1:] {
		if name, value, found := strings.Cut(line, ":"); found {
			headers = append(headers, Header{strings.ToLower(name), strings.TrimSpace(value)})
		}
	}
	return headers
}

// TestHeadersLeaveInTheListedOrder sends every header set to a server that
// echoes what arrived: a Chrome preset's own header order would otherwise move
// the headers it does not know behind the ones it does.
func TestHeadersLeaveInTheListedOrder(t *testing.T) {
	address := echoServer(t)
	session := testSession(t, "")
	// Puts a cookie in the jar, so the cookie slots are filled.
	if _, err := Get(t.Context(), session, address, nil); err != nil {
		t.Fatal(err)
	}

	bodies := map[string]string{
		"get_5s_first_flow / post_small_array_payload":        "body",
		"get_turnstile_first_flow / post_click_array_payload": "body",
		"post_big_array_payload":                              "body",
		"send_hash":                                           "md=1",
		"solve_jsd":                                           "payload",
	}
	for _, set := range referenceHeaderSets() {
		var reply Reply
		var err error
		if body, post := bodies[set.reference]; post {
			reply, err = Post(t.Context(), session, address, set.headers, body)
		} else {
			reply, err = Get(t.Context(), session, address, set.headers)
		}
		if err != nil {
			t.Fatalf("%s: %v", set.reference, err)
		}
		got := arrived(reply)
		// What the list leaves out (host, an automatic content length) follows
		// it.
		if len(got) < len(set.want) || !slices.Equal(names(got[:len(set.want)]), set.want) {
			t.Errorf("%s arrived as %v", set.reference, names(got))
			continue
		}
		// The empty Cookie header is where the jar's cookies land.
		if _, slot := value(set.headers, "cookie"); slot {
			if cookie, _ := value(got, "cookie"); !strings.Contains(cookie, "echo=1") {
				t.Errorf("%s: the cookie slot carried %q", set.reference, cookie)
			}
		}
	}
}

func TestCookiesKeepTheFirstOfARepeatedName(t *testing.T) {
	address := echoServer(t)
	session := testSession(t, "")
	if _, err := Get(t.Context(), session, address, nil); err != nil {
		t.Fatal(err)
	}
	cookies, err := Cookies(session, address)
	if err != nil || len(cookies) != 1 || cookies["echo"] != "1" {
		t.Errorf("got %v, %v", cookies, err)
	}
}
