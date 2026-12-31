package ext

// The Cloudflare workflows, following the reference flow CloudFlare.py (v0.2).
//
// The reference flow is one class in one file. This file is the same flow as
// methods, under the reference flow's names in Go's casing and in the same
// order, so a new reference version can be compared with it section by section.
// What the SDK adds stands where the reference flow sets up its instance, after
// the patterns:
//
//   - kept holds what steps 1 and 10 named, for the runs after; the reference
//     flow asks for both when it is built.
//   - cloudflareRun is one run. It sends every browser-side request through the
//     caller's session, with the headers in exactly their order. Its identity
//     holds what the reference flow keeps in self.user_agent and the other
//     header fields.
//   - postToEz runs a step through the client, and its answer's required method
//     checks that it holds the fields the next step needs.
//   - isSitePath keeps the addresses a challenge page names on the page's site,
//     and scrawlJsdPage follows its redirect only within the site; the
//     reference flow requests them wherever they point.
//
// cloudflare_workflow.md describes the flows, and where they differ from the
// reference flow on purpose.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/EZXLabs/ezcapsolver-go"
	"github.com/EZXLabs/ezcapsolver-go/ext/internal/json5"
	"github.com/EZXLabs/lkrequest-go/lkrequest"
	"github.com/klauspost/compress/zstd"
	"golang.org/x/net/idna"
)

// pageSpace is what the reference flow's patterns mean by `\s`: Python's
// whitespace, which is Unicode's White_Space and the separators U+001C to
// U+001F, as the body of a character class. RE2's own `\s` covers ASCII only.
const pageSpace = `\t\n\v\f\r\x{1C}-\x{1F} \x{85}\x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}`

// jsString matches a single- or double-quoted JavaScript string literal,
// escapes and line continuations included.
const jsString = `'(?:\\(?:\r\n|(?s:.))|[^'\\\r\n])*'|"(?:\\(?:\r\n|(?s:.))|[^"\\\r\n])*"`

// pagePattern compiles one of the patterns below, reading `\s` as Python does.
func pagePattern(source string) *regexp.Regexp {
	return regexp.MustCompile(strings.ReplaceAll(source, `\s`, "["+pageSpace+"]"))
}

var (
	// optionsStart is the assignment of the challenge page's options object.
	optionsStart = pagePattern(`window\s*\.\s*_cf_chl_opt\s*=\s*`)
	// scriptAddress is the challenge script address the page loads, as
	// `.src = '...'`.
	scriptAddress = pagePattern(`\.\s*src\s*=\s*(` + jsString + `)`)
	// historyAddress is the path the page rewrites its address to while the
	// challenge runs.
	historyAddress = pagePattern(
		`\bhistory\s*\.\s*replaceState\s*\(\s*null\s*,\s*null\s*,\s*(` + jsString + `)`)
	// expressionSuffix is what follows a value that is only part of a larger
	// expression: comments and whitespace, then an operator, a member access, a
	// call, or `in` / `instanceof`. Anchored, as the reference flow's match is.
	expressionSuffix = pagePattern(
		`^(?:\s|//[^\r\n]*|/\*(?s:.)*?\*/)*(?:[.(\[?:,+*/%<>=!&|^\x60-]|\b(?:in|instanceof)\b)`)
	// challengeToken is the challenge token inside cUPMDTk.
	challengeToken = regexp.MustCompile(`__cf_chl_tk=[^` + pageSpace + `&]*`)
	// precursorBtoa is the call a precursor challenge page computes some options
	// with. Anchored, as the reference flow's match at a position is.
	precursorBtoa = pagePattern(`^btoa\s*\(\s*String\s*\(\s*([0-9]+)\s*\)\s*\)`)
	// serverTimingDesc is the desc parameter of a Server-Timing header.
	serverTimingDesc = regexp.MustCompile(`(?i)(?:^|;)[ \t]*desc[ \t]*=[ \t]*"([^"]*)"`)
)

// requiredOptions are the options a challenge page must carry, each as a
// non-empty string. mdrd may be left out, but must be a string when it is there.
var requiredOptions = [...]string{
	"cvId", "cZone", "cType", "cRay", "cH", "cUPMDTk", "cFPWv", "cITimeS", "fa", "md",
}

// replacePrecursorBtoa replaces each `btoa(String(<digits>))` outside strings
// and comments by its result (`_replace_precursor_btoa`).
//
// A precursor challenge page computes some options with that call, which a
// static reader cannot run. Each call becomes the JSON string it evaluates to,
// the base64 of the digits, so the options read as before. Strings and comments
// are copied unchanged, and a number beyond Number.MAX_SAFE_INTEGER is left as
// it is. Unlike Python, so is one written in digits other than ASCII ones.
func replacePrecursorBtoa(source string) string {
	var output strings.Builder
	index := 0
	for index < len(source) {
		rest := source[index:]
		// A string literal: copy it through its closing quote, escapes included.
		if quote := rest[0]; quote == '\'' || quote == '"' {
			end := 1
			for end < len(rest) {
				current := rest[end]
				end++
				if current == '\\' && end < len(rest) {
					end++
					continue
				}
				if current == quote {
					break
				}
			}
			output.WriteString(rest[:end])
			index += end
			continue
		}
		// A line comment: copy it through the end of its line.
		if strings.HasPrefix(rest, "//") {
			lineEnd := strings.IndexByte(rest, '\n')
			if lineEnd < 0 {
				output.WriteString(rest)
				break
			}
			output.WriteString(rest[:lineEnd+1])
			index += lineEnd + 1
			continue
		}
		// A block comment: copy it through its closing "*/".
		if strings.HasPrefix(rest, "/*") {
			commentEnd := strings.Index(rest[2:], "*/")
			if commentEnd < 0 {
				output.WriteString(rest)
				break
			}
			output.WriteString(rest[:commentEnd+4])
			index += commentEnd + 4
			continue
		}
		// The call can only start where an identifier does. Python reads the
		// character before the first one as "", which counts as "_$".
		character, width := utf8.DecodeRuneInString(rest)
		previous, _ := utf8.DecodeLastRuneInString(source[:index])
		afterIdentifier := index == 0 || previous == '_' || previous == '$' ||
			unicode.IsLetter(previous) || unicode.IsNumber(previous)
		if (unicode.IsLetter(character) || character == '_' || character == '$') && !afterIdentifier {
			if match := precursorBtoa.FindStringSubmatch(rest); match != nil {
				timestamp, err := strconv.ParseUint(match[1], 10, 64)
				// Number.MAX_SAFE_INTEGER, the largest integer JavaScript holds exactly.
				if err == nil && timestamp <= 9007199254740991 {
					digits := strconv.FormatUint(timestamp, 10)
					output.WriteString(`"` + base64.StdEncoding.EncodeToString([]byte(digits)) + `"`)
					index += len(match[0])
					continue
				}
			}
		}
		output.WriteString(rest[:width])
		index += width
	}
	return output.String()
}

// The reference flow's response dataclasses have no types of their own here.
// ChallengeResponse, TurnstileScriptResponse and JsdPageResponse are
// CloudflareMainBody, CloudflareTurnstileScript and CloudflareJsdPage in the
// task model, because steps take them back. PngResponse is the two results of
// getPng, and the others are the cloudflareAnswer of their step.

// kept is one answer of the service, fetched on first use and kept until a
// step reports it retired.
type kept[T any] struct {
	// turn is held, as its one buffered slot, by whoever reads, fetches or
	// discards the answer. It is a channel rather than a mutex so that a caller
	// waiting for another one's fetch can give up when its context ends.
	turn chan struct{}
	// value is the answer: nil before the first fetch, after a failed one, and
	// after a discard.
	value *T
}

// newKept returns an empty slot.
func newKept[T any]() *kept[T] {
	return &kept[T]{turn: make(chan struct{}, 1)}
}

// get returns the kept answer, or the one fetch returns when there is none.
//
// The turn is held while fetch runs, so callers arriving meanwhile wait for its
// answer instead of paying for one of their own. A failed fetch keeps nothing,
// and the next caller fetches again. The pointer it returns names this answer
// to discard.
func (k *kept[T]) get(ctx context.Context, fetch func(context.Context) (T, error)) (*T, error) {
	select {
	case k.turn <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-k.turn }()
	if k.value != nil {
		return k.value, nil
	}
	value, err := fetch(ctx)
	if err != nil {
		return nil, err
	}
	k.value = &value
	return k.value, nil
}

// discard drops retired, which a step reported no longer supported, so the next
// get fetches a replacement.
//
// A replacement another run already fetched is kept, so runs that ran into the
// same retired answer together pay for one new one. When ctx ends first,
// nothing is dropped, and the next run to meet the retired answer drops it.
func (k *kept[T]) discard(ctx context.Context, retired *T) {
	select {
	case k.turn <- struct{}{}:
	case <-ctx.Done():
		return
	}
	if k.value == retired {
		k.value = nil
	}
	<-k.turn
}

// cloudflareReply is what a browser-side request brought back.
type cloudflareReply struct {
	// status is the HTTP status code.
	status int
	// headers are the response headers, names in lowercase, in the order
	// lkrequest reports them.
	headers [][2]string
	// body is the response body, already decompressed when Content-Encoding
	// declares it.
	body []byte
}

// text is the body as text, read leniently as UTF-8 (`response.text()`): each
// sequence of bytes that is cut short or invalid becomes one U+FFFD, as in a
// browser.
func (r *cloudflareReply) text() string {
	if utf8.Valid(r.body) {
		return string(r.body)
	}
	var text strings.Builder
	for rest := r.body; len(rest) > 0; {
		character, width := utf8.DecodeRune(rest)
		if character == utf8.RuneError && width == 1 {
			// The bytes after it belong to the same sequence while they could
			// still have completed a character.
			for width < len(rest) && !utf8.FullRune(rest[:width+1]) {
				width++
			}
		}
		text.WriteRune(character)
		rest = rest[width:]
	}
	return text.String()
}

// header returns one response header by its lowercase name, and whether it was
// sent (`response.headers.get(name)`): the first of repeated ones, and an empty
// string for a value that is not visible ASCII, as lkrequest's Python binding
// reads them.
func (r *cloudflareReply) header(name string) (string, bool) {
	for _, header := range r.headers {
		if header[0] == name {
			return asciiHeader(header[1]), true
		}
	}
	return "", false
}

// asciiHeader is a header value as lkrequest's Python binding reads it: an empty
// string unless it is visible ASCII.
func asciiHeader(value string) string {
	for index := range len(value) {
		if character := value[index]; character != '\t' && (character < ' ' || character > '~') {
			return ""
		}
	}
	return value
}

// cloudflareRun is one run: the workflows, the caller's session, and the browser
// identity every request presents.
type cloudflareRun struct {
	*Cloudflare
	// session is the caller's; it stays open, because it belongs to the caller.
	session *lkrequest.Session
	// identity is the browser every request presents, as the Cloudflare value
	// keeps it.
	identity *CloudflareBrowser
}

// get sends a GET with headers, in their order. The status is not checked.
func (r *cloudflareRun) get(ctx context.Context, address string, headers [][2]string) (*cloudflareReply, error) {
	return r.send(ctx, r.session.Get(address), "GET", address, headers)
}

// post sends a POST of body with headers, in their order. The status is not
// checked.
func (r *cloudflareRun) post(
	ctx context.Context, address string, headers [][2]string, body []byte,
) (*cloudflareReply, error) {
	return r.send(ctx, r.session.Post(address).SetBodyBytes(body), "POST", address, headers)
}

// send sends a request with its headers in exactly the given order, within 30
// seconds, and copies its response out.
//
// A Chrome preset has a header order of its own, which moves every header it
// does not know (cf-chl, the full client hints) behind the ones it does, so each
// request sets its own order; anything the list leaves out, such as the jar's
// cookies, follows it.
func (r *cloudflareRun) send(
	ctx context.Context, request *lkrequest.Request, method, address string, headers [][2]string,
) (*cloudflareReply, error) {
	for _, header := range headers {
		request = request.AddHeader(header[0], header[1])
	}
	for _, header := range headers {
		request = request.AddHeaderOrder(header[0])
	}
	response, err := request.SetTimeout(30_000).SendWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %s %s: %w", ErrCloudflareBrowserRequest, method, address, err)
	}
	defer response.Close()
	reply := &cloudflareReply{
		status:  response.StatusCode(),
		headers: make([][2]string, response.HeaderCount()),
		// The body lives in lkrequest's memory until Close.
		body: bytes.Clone(response.Body()),
	}
	for index := range reply.headers {
		name, value := response.HeaderAt(index)
		reply.headers[index] = [2]string{name, value}
	}
	return reply, nil
}

// cookies returns the cookies the session holds for address; the first of a name
// wins. The map is never nil without an error.
func (r *cloudflareRun) cookies(address string) (map[string]string, error) {
	held, err := r.session.GetCookies(address)
	if err != nil {
		return nil, fmt.Errorf("%w: reading the session's cookies: %w", ErrCloudflare, err)
	}
	cookies := make(map[string]string, len(held))
	for _, cookie := range held {
		if _, seen := cookies[cookie.Name]; !seen {
			cookies[cookie.Name] = cookie.Value
		}
	}
	return cookies, nil
}

// proxyError is the error of a request answered with the status 0, which the
// reference flow reads as a failed proxy.
func proxyError(method, address string) error {
	return fmt.Errorf("%w: %s %s: proxy error (status 0)", ErrCloudflareBrowserRequest, method, address)
}

// keptBrowser returns the browser to present: the one an earlier step 1 of this
// Cloudflare value named, or, the first time, a new one.
func (c *Cloudflare) keptBrowser(ctx context.Context) (*CloudflareBrowser, error) {
	return c.browser.get(ctx, c.getSupportUaVersion)
}

// keptTurnstileVersion returns the Turnstile version standalone widgets load:
// the one an earlier step 10 of this Cloudflare value named, or, the first time,
// a new one.
func (c *Cloudflare) keptTurnstileVersion(ctx context.Context) (*string, error) {
	return c.turnstileVersion.get(ctx, c.getSupportVersion)
}

// renewBrowser drops the browser a step refused, and asks step 1 for a new one
// at once.
//
// The session belongs to the caller, so the run itself is not retried: the
// caller builds a session for the new browser, which the next
// [Cloudflare.Browser] returns without another step 1.
func (r *cloudflareRun) renewBrowser(ctx context.Context) error {
	r.browser.discard(ctx, r.identity)
	r.logger().WarnContext(ctx,
		"the service no longer supports the cloudflare browser; asking step 1 for a new one",
		"user_agent", r.identity.UserAgent)
	_, err := r.keptBrowser(ctx)
	return err
}

// renewTurnstileVersion drops the Turnstile version step 4 refused, and asks
// step 10 for a new one at once. The run is not retried; the next one loads the
// widget at the new version.
func (c *Cloudflare) renewTurnstileVersion(ctx context.Context, retired *string) error {
	c.turnstileVersion.discard(ctx, retired)
	c.logger().WarnContext(ctx,
		"the service no longer supports the Turnstile version; asking step 10 for a new one",
		"now_version", *retired)
	_, err := c.keptTurnstileVersion(ctx)
	return err
}

// getSupportUaVersion is step 1: the browser identity the service supports
// (`get_support_ua_version`).
func (c *Cloudflare) getSupportUaVersion(ctx context.Context) (CloudflareBrowser, error) {
	uaSolution, err := c.postToEz(ctx, &ezcapsolver.CloudflareTask{Step: ezcapsolver.CloudflareStepUAVersion})
	if err != nil {
		return CloudflareBrowser{}, err
	}
	if err := uaSolution.required("user_agent", "sec_ch_ua", "sec_ch_ua_full_version",
		"sec_ch_ua_full_version_list", "accept_language", "sec_ch_ua_platform_version"); err != nil {
		return CloudflareBrowser{}, err
	}
	c.logger().InfoContext(ctx, "cloudflare step 1 named the browser to present; later runs reuse it",
		"user_agent", uaSolution.UserAgent)
	return CloudflareBrowser{
		UserAgent:              uaSolution.UserAgent,
		SecChUa:                uaSolution.SecChUa,
		SecChUaFullVersion:     uaSolution.SecChUaFullVersion,
		SecChUaFullVersionList: uaSolution.SecChUaFullVersionList,
		AcceptLanguage:         uaSolution.AcceptLanguage,
		SecChUaPlatformVersion: uaSolution.SecChUaPlatformVersion,
	}, nil
}

// getSupportVersion is step 10: the Turnstile version the service supports
// (`get_support_version`).
func (c *Cloudflare) getSupportVersion(ctx context.Context) (string, error) {
	versionSolution, err := c.postToEz(ctx,
		&ezcapsolver.CloudflareTask{Step: ezcapsolver.CloudflareStepTurnstileVersion})
	if err != nil {
		return "", err
	}
	if err := versionSolution.required("now_version"); err != nil {
		return "", err
	}
	c.logger().InfoContext(ctx, "cloudflare step 10 named the Turnstile version; later runs reuse it",
		"now_version", versionSolution.NowVersion)
	return versionSolution.NowVersion, nil
}

// cloudflareAnswer is the answer to one step.
type cloudflareAnswer struct {
	ezcapsolver.CloudflareSolution
	step ezcapsolver.CloudflareStep
	// sent holds the answer's fields by their names on the wire. The model alone
	// cannot tell a field left out from an empty one, and an empty turnPageUrl
	// has a meaning of its own.
	sent map[string]json.RawMessage
}

// required fails unless the answer holds every field the next step needs, named
// as on the wire. A null field counts as left out, and the first missing one
// names the error.
func (a *cloudflareAnswer) required(fields ...string) error {
	for _, field := range fields {
		if value, sent := a.sent[field]; !sent || string(value) == "null" {
			return fmt.Errorf("%w: step %d returned no `%s`", ErrCloudflare, a.step, field)
		}
	}
	return nil
}

// turnstileScript is the answer to step 4 as steps 5 and 7 take it back, whole.
func (a *cloudflareAnswer) turnstileScript() (*ezcapsolver.CloudflareTurnstileScript, error) {
	if err := a.required("payload", "second_flow_url", "TurnstilecH", "encodePayload"); err != nil {
		return nil, err
	}
	return &ezcapsolver.CloudflareTurnstileScript{
		Payload:       a.Payload,
		SecondFlowURL: a.SecondFlowURL,
		TurnstileCH:   a.TurnstileCH,
		EncodePayload: a.EncodePayload,
	}, nil
}

// postToEz runs one step and returns its answer (`post_to_ez`).
//
// A failed step is logged with its number, because the error does not say which
// step it came from, and then returned as it is.
func (c *Cloudflare) postToEz(ctx context.Context, task *ezcapsolver.CloudflareTask) (*cloudflareAnswer, error) {
	c.logger().DebugContext(ctx, "running a cloudflare step", "step", int(task.Step))
	solved, err := c.client.SyncSolveCloudFlareTaskProxyless(ctx, task)
	if err != nil {
		c.logger().WarnContext(ctx, "cloudflare step failed", "step", int(task.Step), "error", err)
		return nil, err
	}
	answer := &cloudflareAnswer{CloudflareSolution: solved.Solution, step: task.Step}
	// The client has read the same JSON into the model, so this cannot fail.
	if err := json.Unmarshal(solved.Raw, &answer.sent); err != nil {
		return nil, fmt.Errorf("%w: reading the answer to step %d: %w", ErrCloudflare, task.Step, err)
	}
	return answer, nil
}

// hasErrorCode reports whether err is the service refusing a step with code.
func hasErrorCode(err error, code string) bool {
	var refusal *ezcapsolver.APIError
	return errors.As(err, &refusal) && refusal.ErrorCode == code
}

// pageError is the error about a page the flow cannot read.
func pageError(format string, arguments ...any) error {
	return fmt.Errorf("%w: challenge page: "+format, append([]any{ErrCloudflare}, arguments...)...)
}

// isSitePath reports whether an address a challenge page names is a path on
// the page's own site.
//
// The flow appends both addresses to the site as text, so each must start with
// a single `/`. Anything else moves the address off the site: `@host` turns the
// site into userinfo, `.suffix` or `suffix` extends its host, and `:port`
// changes its port. A leading `//` or `/\` would name another host to any URL
// resolver, such as a browser's, and so would one hidden behind a tab or a
// newline, which URL parsers drop.
func isSitePath(address string) bool {
	return strings.HasPrefix(address, "/") &&
		!strings.HasPrefix(address, "//") && !strings.HasPrefix(address, `/\`) &&
		!strings.ContainsAny(address, "\t\n\r")
}

// scrape5sFirstPage reads a challenge page into the main_body the steps take
// (`scrape_5s_first_page`).
//
// Every rule follows the reference flow, so the same pages pass and fail. The
// page assigns its options as a JavaScript object literal, which is read as the
// reference flow's json5 reads it, stopping where the object ends. domainFull is
// the page address; the history path is appended to its origin.
func scrape5sFirstPage(html, domainFull string) (*ezcapsolver.CloudflareMainBody, error) {
	if !strings.Contains(html, "cf_chl_rt_tk") {
		return nil, pageError("no 5-second challenge found")
	}
	optionsMatch := optionsStart.FindStringIndex(html)
	if optionsMatch == nil {
		return nil, pageError("`window._cf_chl_opt` not found")
	}
	script, _, _ := strings.Cut(html[optionsMatch[1]:], "</script>")
	script = replacePrecursorBtoa(script)
	optionsEnd, closed := json5.ObjectEnd(script)
	if !closed {
		return nil, pageError("`window._cf_chl_opt` is not a closed object")
	}
	options, err := json5.Parse(script[:optionsEnd])
	if err != nil {
		return nil, pageError("`window._cf_chl_opt` is not a static object: %w", err)
	}
	if expressionSuffix.MatchString(script[optionsEnd:]) {
		return nil, pageError("`window._cf_chl_opt` is part of an expression, not a static object")
	}
	values := make(map[string]string, len(requiredOptions))
	for _, key := range requiredOptions {
		option, _ := options.Field(key)
		value, isString := option.Text()
		if !isString || value == "" {
			return nil, pageError("option `%s` is missing or is not a non-empty string", key)
		}
		values[key] = value
	}
	if mdrd, present := options.Field("mdrd"); present {
		if _, isString := mdrd.Text(); !isString {
			return nil, pageError("option `mdrd` is not a string")
		}
	}

	// readAddress decodes the first string literal the pattern captures after the
	// options object. The reference flow searches the whole script from there, so
	// a word boundary sees the text before it. That text is always the "}" that
	// closes the object, which no word character is, so searching the rest on its
	// own finds the same match. The address must be a path on the page's own
	// site; see isSitePath.
	readAddress := func(pattern *regexp.Regexp, what string) (string, error) {
		addressMatch := pattern.FindStringSubmatch(script[optionsEnd:])
		if addressMatch == nil {
			return "", pageError("%s not found", what)
		}
		address, err := json5.DecodeString(addressMatch[1])
		if err != nil {
			return "", pageError("%s cannot be read: %w", what, err)
		}
		if address == "" {
			return "", pageError("%s is empty", what)
		}
		if !isSitePath(address) {
			return "", pageError("%s is not a path on the site", what)
		}
		return address, nil
	}
	scriptURL, err := readAddress(scriptAddress, "challenge script address")
	if err != nil {
		return nil, err
	}
	historyPath, err := readAddress(historyAddress, "history path")
	if err != nil {
		return nil, err
	}
	_, token, _ := strings.Cut(historyPath, "cf_chl_rt_tk=")
	token, _, _ = strings.Cut(token, "&")
	token, _, _ = strings.Cut(token, "#")
	if token == "" {
		return nil, pageError("the history path has no `cf_chl_rt_tk` token")
	}

	origin, err := pageOrigin(domainFull)
	if err != nil {
		return nil, err
	}
	payloadJSON, err := options.Compact()
	if err != nil {
		return nil, pageError("`window._cf_chl_opt` cannot be re-encoded: %w", err)
	}
	return &ezcapsolver.CloudflareMainBody{
		Payload:                   base64.StdEncoding.EncodeToString([]byte(payloadJSON)),
		URL:                       scriptURL,
		CH:                        values["cH"],
		CUPMDTk:                   values["cUPMDTk"],
		ConcatHistoryReplaceState: origin + historyPath,
	}, nil
}

// defaultPorts maps the schemes a page address may have to the port its origin
// leaves out.
var defaultPorts = map[string]uint64{"http": 80, "https": 443, "ws": 80, "wss": 443, "ftp": 21}

// hostProfile maps a host that is not ASCII to its ASCII form as browsers do
// (UTS 46 with the URL Standard's settings).
var hostProfile = idna.New(
	idna.MapForLookup(),
	idna.BidiRule(),
	idna.Transitional(false),
	idna.StrictDomainName(false),
	idna.CheckHyphens(false),
	idna.CheckJoiners(true),
)

// pageOrigin is the page's scheme://host[:port], serialised the way a browser
// does, which scrape_5s_first_page works out in place: the host IDNA-encoded,
// an IPv6 host in brackets, the scheme's default port left out.
func pageOrigin(domainFull string) (string, error) {
	pageURL, err := url.Parse(domainOf(domainFull))
	if err != nil {
		return "", pageError("the page address %q is not a valid URL: %w", domainFull, err)
	}
	defaultPort, known := defaultPorts[pageURL.Scheme]
	host := strings.ToLower(pageURL.Hostname())
	if !known || host == "" {
		return "", pageError("the page address %q is not a usable URL", domainFull)
	}
	if strings.ContainsFunc(host, func(character rune) bool { return character >= utf8.RuneSelf }) {
		if host, err = hostProfile.ToASCII(host); err != nil {
			return "", pageError("the page address %q has an invalid host: %w", domainFull, err)
		}
	}
	if strings.ContainsFunc(host, unicode.IsSpace) || strings.ContainsAny(host, `\%#/?`) {
		return "", pageError("the page address %q has an invalid host", domainFull)
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if pageURL.Port() != "" {
		port, err := strconv.ParseUint(pageURL.Port(), 10, 16)
		if err != nil {
			return "", pageError("the page address %q has an invalid port", domainFull)
		}
		if port != defaultPort {
			host += ":" + strconv.FormatUint(port, 10)
		}
	}
	return pageURL.Scheme + "://" + host, nil
}

// scrawlJsdPage reads the page's parameters and loads its script
// (`scrawl_jsd_page`).
//
// The parameters are read by fixed markers rather than a parser, as the
// reference flow does, so the same pages pass and fail. main.js answers with a
// redirect to the script itself, which is followed when it stays on the page's
// site. domain is the page's scheme://netloc.
func (r *cloudflareRun) scrawlJsdPage(
	ctx context.Context, pageHTML, domain string, isPrecursor bool,
) (*ezcapsolver.CloudflareJsdPage, error) {
	_, paramsSource, found := strings.Cut(pageHTML, "window.__CF$cv$params={")
	paramsObject, _, closed := strings.Cut(paramsSource, "}")
	if !found || !closed {
		return nil, pageError("JSD page: the `__CF$cv$params` assignment is missing")
	}
	rSource, startsWithR := strings.CutPrefix(paramsObject, "r:'")
	paramsR, _, rClosed := strings.Cut(rSource, "'")
	if !startsWithR || !rClosed || paramsR == "" {
		return nil, pageError("JSD page: `r` is missing or empty")
	}
	paramsT := ""
	if _, tSource, hasT := strings.Cut(paramsObject, ",t:"); hasT {
		quoted, isQuoted := strings.CutPrefix(tSource, "'")
		value, _, tClosed := strings.Cut(quoted, "'")
		if !isQuoted || !tClosed {
			return nil, pageError("JSD page: `t` must be a quoted string")
		}
		paramsT = value
	}
	paramsAPI := strings.Contains(paramsObject, ",api:")

	scriptKind := "jsd"
	if isPrecursor {
		scriptKind = "precursor"
	}
	mainJsURL := domain + "/cdn-cgi/challenge-platform/scripts/" + scriptKind + "/main.js?" +
		url.Values{"ray": {paramsR}}.Encode()
	headers := [][2]string{
		{"sec-ch-ua-platform", `"Windows"`},
		{"user-agent", r.identity.UserAgent},
		{"sec-ch-ua", r.identity.SecChUa},
		{"sec-ch-ua-mobile", "?0"},
		{"accept", "*/*"},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "no-cors"},
		{"sec-fetch-dest", "script"},
		{"accept-encoding", "gzip, deflate, br, zstd"},
		{"accept-language", r.identity.AcceptLanguage},
	}

	// getScriptResponse loads one of the two scripts with headers. A status of 0
	// means the proxy failed, which ends the run.
	getScriptResponse := func(requestURL string) (*cloudflareReply, error) {
		scriptResponse, err := r.get(ctx, requestURL, headers)
		if err != nil {
			return nil, err
		}
		if scriptResponse.status == 0 {
			r.logger().DebugContext(ctx, "the proxy failed", "url", requestURL, "body", scriptResponse.text())
			return nil, proxyError("GET", requestURL)
		}
		return scriptResponse, nil
	}

	response, err := getScriptResponse(mainJsURL)
	if err != nil {
		return nil, err
	}
	if response.status != 302 {
		return nil, fmt.Errorf("%w: the %s script answered %d instead of a redirect",
			ErrCloudflare, scriptKind, response.status)
	}

	location, _ := response.header("location")
	if location == "" {
		return nil, fmt.Errorf("%w: the %s script redirect has no location", ErrCloudflare, scriptKind)
	}
	redirectURL, err := urlJoin(mainJsURL, location)
	if err != nil {
		return nil, fmt.Errorf("%w: the %s script redirect %q is not a valid URL: %w",
			ErrCloudflare, scriptKind, location, err)
	}
	// Follow only a redirect that stays on the page's site: one anywhere else
	// could aim the session at any host, internal ones included, and hand what
	// answers to step 11. Comparing text needs no second URL parser to agree
	// with lkrequest's: whatever authority a parser reads, it ends no later than
	// the slash after domain, which both addresses share.
	if !strings.HasPrefix(redirectURL, domain+"/") {
		return nil, fmt.Errorf("%w: the %s script redirects off the site's origin", ErrCloudflare, scriptKind)
	}
	redirectedResponse, err := getScriptResponse(redirectURL)
	if err != nil {
		return nil, err
	}
	return &ezcapsolver.CloudflareJsdPage{
		ParamsR:    paramsR,
		ParamsT:    paramsT,
		ParamsAPI:  paramsAPI,
		ScriptText: base64.StdEncoding.EncodeToString([]byte(redirectedResponse.text())),
	}, nil
}

// urlJoin resolves reference against base, as Python's `urljoin` does for a
// usual address. A path on the site, which is what Cloudflare answers with, is
// taken as written; lkrequest resolves its dot segments when it sends it.
func urlJoin(base, reference string) (string, error) {
	if strings.HasPrefix(reference, "/") && !strings.HasPrefix(reference, "//") {
		return withoutFragment(domainOf(base) + reference), nil
	}
	baseURL, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	joined, err := baseURL.Parse(reference)
	if err != nil {
		return "", err
	}
	return withoutFragment(joined.String()), nil
}

// genTurnstileRandomValue is the per-load segment of a Turnstile page address
// (`GenTurnstileRandomValue`): five characters drawn from `[a-z0-9]`.
func genTurnstileRandomValue() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	value := make([]byte, 5)
	for index := range value {
		value[index] = alphabet[rand.IntN(len(alphabet))]
	}
	return string(value)
}

// randint is Python's `random.randint(low, high)`, in milliseconds: from low to
// high, both included.
func randint(low, high int) time.Duration {
	return time.Duration(low+rand.IntN(high-low+1)) * time.Millisecond
}

// fixURLPath gives an address `/` as its path when it has none (`fix_url_path`).
//
// `https://example.com` becomes `https://example.com/`, and
// `https://example.com?a=1` becomes `https://example.com/?a=1`.
func fixURLPath(address string) string {
	end, found := authorityEnd(address)
	if !found || strings.HasSuffix(address[:end], "://") || strings.HasPrefix(address[end:], "/") {
		return address
	}
	return address[:end] + "/" + address[end:]
}

// authorityEnd is where the authority of an address ends: at the first "/", "?"
// or "#" after "://", or with the address. It reports false without a "://".
func authorityEnd(address string) (int, bool) {
	protocolEnd := strings.Index(address, "://")
	if protocolEnd < 0 {
		return 0, false
	}
	start := protocolEnd + len("://")
	if length := strings.IndexAny(address[start:], "/?#"); length >= 0 {
		return start + length, true
	}
	return len(address), true
}

// domainOf is the scheme://netloc of an address, as the reference flow's
// `urlsplit` splits a usual one: the scheme lowercased, the authority as
// written.
func domainOf(address string) string {
	end, found := authorityEnd(address)
	if !found {
		return "://"
	}
	scheme, authority, _ := strings.Cut(address[:end], "://")
	return strings.ToLower(scheme) + "://" + authority
}

// withoutFragment is an address without its fragment, and without the "?" of an
// empty query, which Python's `urlunsplit` drops too.
func withoutFragment(address string) string {
	address, _, _ = strings.Cut(address, "#")
	if path, query, _ := strings.Cut(address, "?"); query == "" {
		return path
	}
	return address
}

// SolveChallenge clears the Cloudflare challenge on a page you fetched, through
// your session.
//
// Prepare the session and the page first:
//
//  1. [Cloudflare.Browser] names the browser to present.
//  2. Build session from your own lkrequest client, with the TLS fingerprint of
//     that browser's Chrome version, through your proxy and with redirects off
//     (DisableRedirects): the flows read some of them themselves.
//  3. Fetch the page through session, sending that browser's headers.
//
// A page without a challenge returns a nil clearance and a nil error at once. A
// challenge page runs steps 2 to 9, fetching and posting what each step names,
// then submits the final form back to the page; when the page answers that with
// a precursor challenge, the steps run once more on it. A JSD or precursor
// challenge loads its script, runs step 11 and posts what it returns. Every
// request goes through session, which stays open, so the cookies Cloudflare
// issues land in it: keep using it for the site.
//
// Every step is a CloudFlareTaskProxyless task on the synchronous endpoint, so a
// run costs 7 or 8 tasks for a challenge page (step 7 runs only when Cloudflare
// asks for a click), 4 when the page embeds no Turnstile, twice that for a
// precursor challenge, or 1 for a JSD challenge. Step 2 or 11 answering
// Cloudflare_UA_NOT_SUPPORTED means the service has retired the browser: step 1
// is asked for a new one at once, the error is returned, and
// [Cloudflare.Browser] returns the new browser. Build a session for it, fetch
// the page again and call this again.
//
// Errors match [ErrCloudflare] when the run cannot go on: an unusable
// websiteURL, a page or a step answer missing what the next step needs, a page
// or script redirect pointing off the site, or a submission Cloudflare did not
// accept; and [ErrCloudflareBrowserRequest] when a request through session
// fails. An API call fails with the error the client returned, as from
// [ezcapsolver.EzCapSolverClient.SyncSolveCloudFlareTaskProxyless]: a retired
// browser comes back as an [*ezcapsolver.APIError] with the code
// Cloudflare_UA_NOT_SUPPORTED. Canceling ctx ends the run.
func (c *Cloudflare) SolveChallenge(
	ctx context.Context, session *lkrequest.Session, websiteURL, html string,
) (*CloudflareClearance, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	if session == nil {
		return nil, fmt.Errorf("%w: a session is required", ErrCloudflare)
	}
	domainFull := fixURLPath(websiteURL)
	domain := domainOf(domainFull)

	isChallenge := strings.Contains(html, "cf_chl_rt_tk")
	if !isChallenge && !strings.Contains(html, "__CF$cv$params=") {
		c.logger().InfoContext(ctx, "cloudflare did not challenge the page")
		return nil, nil
	}
	identity, err := c.keptBrowser(ctx)
	if err != nil {
		return nil, err
	}
	run := &cloudflareRun{Cloudflare: c, session: session, identity: identity}
	var clearance *CloudflareClearance
	if isChallenge {
		clearance, err = run.solveNormalChallenge(ctx, html, domainFull, domain)
	} else {
		clearance, err = run.solveJsd(ctx, html, domainFull, domain)
	}
	if err != nil {
		return nil, err
	}
	c.logger().InfoContext(ctx, "cloudflare challenge passed", "cookies", len(clearance.Cookies))
	return clearance, nil
}

// solveJsd clears a JSD or precursor page (`solve_jsd`).
//
// In order:
//
//  1. Read `window.__CF$cv$params` from the page and load its script
//     (scrawlJsdPage).
//  2. Step 11 reads the script and returns the submission and where to post it.
//  3. Post the submission. A 200 means the session now holds the clearance
//     cookies.
//
// When step 11 refuses the browser, step 1 is asked for a new one before the
// error is returned, as the reference flow does.
func (r *cloudflareRun) solveJsd(
	ctx context.Context, page, domainFull, domain string,
) (*CloudflareClearance, error) {
	isPrecursor := strings.Contains(page, "/scripts/precursor")
	jsdPage, err := r.scrawlJsdPage(ctx, page, domain, isPrecursor)
	if err != nil {
		return nil, err
	}

	jsdPayload, err := r.postToEz(ctx, &ezcapsolver.CloudflareTask{
		Step:               ezcapsolver.CloudflareStepJSD,
		SecChUaFullVersion: r.identity.SecChUaFullVersion,
		JsdPage:            jsdPage,
		WebsiteURL:         domainFull,
		IsPrecursor:        ezcapsolver.Ptr(isPrecursor),
	})
	if hasErrorCode(err, "Cloudflare_UA_NOT_SUPPORTED") {
		if err := r.renewBrowser(ctx); err != nil {
			return nil, err
		}
	}
	if err != nil {
		return nil, err
	}
	if err := jsdPayload.required("finally_url", "encodePayload"); err != nil {
		return nil, err
	}

	headers := [][2]string{
		{"sec-ch-ua-platform", `"Windows"`},
		{"user-agent", r.identity.UserAgent},
		{"sec-ch-ua", r.identity.SecChUa},
		{"content-type", "text/plain;charset=UTF-8"},
		{"sec-ch-ua-mobile", "?0"},
		{"accept", "*/*"},
		{"origin", domain},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "cors"},
		{"sec-fetch-dest", "empty"},
		{"accept-encoding", "gzip, deflate, br, zstd"},
		{"accept-language", r.identity.AcceptLanguage},
		{"priority", "u=1, i"},
	}
	response, err := r.post(ctx, jsdPayload.FinallyURL, headers, []byte(jsdPayload.EncodePayload))
	if err != nil {
		return nil, err
	}
	if response.status != 200 {
		kind := "jsd"
		if isPrecursor {
			kind = "precursor"
		}
		return nil, fmt.Errorf("%w: the %s submission was rejected with status %d",
			ErrCloudflare, kind, response.status)
	}

	cookies, err := r.cookies(domainFull)
	if err != nil {
		return nil, err
	}
	return &CloudflareClearance{Cookies: cookies, Browser: *r.identity}, nil
}

// get5sScript loads the challenge script and returns it as base64
// (`get_5s_script`).
func (r *cloudflareRun) get5sScript(ctx context.Context, scriptURL, referer string) (string, error) {
	headers := [][2]string{
		{"sec-ch-ua-full-version-list", r.identity.SecChUaFullVersionList},
		{"sec-ch-ua-platform", `"Windows"`},
		{"sec-ch-ua", r.identity.SecChUa},
		{"sec-ch-ua-bitness", `"64"`},
		{"sec-ch-ua-model", `""`},
		{"sec-ch-ua-mobile", "?0"},
		{"sec-ch-ua-arch", `"x86"`},
		{"sec-ch-ua-full-version", r.identity.SecChUaFullVersion},
		{"user-agent", r.identity.UserAgent},
		{"sec-ch-ua-platform-version", r.identity.SecChUaPlatformVersion},
		{"accept", "*/*"},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "no-cors"},
		{"sec-fetch-dest", "script"},
		{"referer", referer},
		{"accept-encoding", "gzip, deflate, br, zstd"},
		{"accept-language", r.identity.AcceptLanguage},
	}

	firstScriptResponse, err := r.get(ctx, scriptURL, headers)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString([]byte(firstScriptResponse.text())), nil
}

// b64decode returns the bytes a payload's base64 stands for, reading it as
// Python's `base64.b64decode(..., validate=True)` does: the standard alphabet,
// exact padding, nothing else in it. what names the payload in the error.
func b64decode(encodePayload, what string) ([]byte, error) {
	// StdEncoding skips line breaks, which Python refuses.
	if strings.ContainsAny(encodePayload, "\r\n") {
		return nil, fmt.Errorf("%w: %s is not base64: it holds a line break", ErrCloudflare, what)
	}
	body, err := base64.StdEncoding.DecodeString(encodePayload)
	if err != nil {
		return nil, fmt.Errorf("%w: %s is not base64: %w", ErrCloudflare, what, err)
	}
	return body, nil
}

// get5sFirstFlow posts step 2's payload and returns the reply
// (`get_5s_first_flow`).
func (r *cloudflareRun) get5sFirstFlow(
	ctx context.Context, firstFlowURL, encodePayload, cH, domain, domainFull string,
) (string, error) {
	// The service returns standard base64; the post carries the bytes it stands
	// for, and content-length counts those bytes.
	firstFlowRequestBody, err := b64decode(encodePayload, "the first flow payload")
	if err != nil {
		return "", err
	}
	headers := [][2]string{
		{"content-length", strconv.Itoa(len(firstFlowRequestBody))},
		{"sec-ch-ua-full-version-list", r.identity.SecChUaFullVersionList},
		{"sec-ch-ua-platform", `"Windows"`},
		{"sec-ch-ua", r.identity.SecChUa},
		{"sec-ch-ua-bitness", `"64"`},
		{"cf-chl-ra", "0"},
		{"sec-ch-ua-mobile", "?0"},
		{"sec-ch-ua-model", `""`},
		{"sec-ch-ua-arch", `"x86"`},
		{"sec-ch-ua-full-version", r.identity.SecChUaFullVersion},
		{"user-agent", r.identity.UserAgent},
		{"content-type", "application/octet-stream"},
		{"cf-chl", cH},
		{"sec-ch-ua-platform-version", r.identity.SecChUaPlatformVersion},
		{"accept", "*/*"},
		{"origin", domain},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "cors"},
		{"sec-fetch-dest", "empty"},
		{"referer", domainFull},
		{"accept-encoding", "gzip, deflate, br, zstd"},
		{"accept-language", r.identity.AcceptLanguage},
		// Where the jar's cookies go: lkrequest merges them into this empty
		// Cookie header.
		{"cookie", ""},
		{"priority", "u=1, i"},
	}

	firstFlowResponse, err := r.post(ctx, firstFlowURL, headers, firstFlowRequestBody)
	if err != nil {
		return "", err
	}
	return firstFlowResponse.text(), nil
}

// getTurnstilePage loads a Turnstile page and returns it as base64
// (`get_turnstile_page`).
func (r *cloudflareRun) getTurnstilePage(ctx context.Context, turnPageURL, referer string) (string, error) {
	headers := [][2]string{
		{"sec-ch-ua", r.identity.SecChUa},
		{"sec-ch-ua-mobile", "?0"},
		{"sec-ch-ua-platform", `"Windows"`},
		{"upgrade-insecure-requests", "1"},
		{"user-agent", r.identity.UserAgent},
		{"accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/jxl,image/avif," +
			"image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7"},
		{"sec-fetch-site", "cross-site"},
		{"sec-fetch-mode", "navigate"},
		{"sec-fetch-user", "?1"},
		{"sec-fetch-dest", "iframe"},
		{"sec-fetch-storage-access", "active"},
		{"referer", referer},
		{"accept-encoding", "gzip, deflate, br, zstd"},
		{"accept-language", r.identity.AcceptLanguage},
		{"priority", "u=0, i"},
	}

	turnstilePageResponse, err := r.get(ctx, turnPageURL, headers)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString([]byte(turnstilePageResponse.text())), nil
}

// getTurnstileFirstFlow posts step 4's payload and returns the reply
// (`get_turnstile_first_flow`).
func (r *cloudflareRun) getTurnstileFirstFlow(
	ctx context.Context, secondFlowURL, encodePayload, turnstileCH, refer string,
) (string, error) {
	// It goes out as the bytes its base64 stands for, as the 5-second first one
	// does.
	turnstileFlowRequestBody, err := b64decode(encodePayload, "the Turnstile first flow payload")
	if err != nil {
		return "", err
	}
	headers := [][2]string{
		{"content-length", strconv.Itoa(len(turnstileFlowRequestBody))},
		{"sec-ch-ua-platform", `"Windows"`},
		{"user-agent", r.identity.UserAgent},
		{"sec-ch-ua", r.identity.SecChUa},
		{"content-type", "application/octet-stream"},
		{"cf-chl", turnstileCH},
		{"cf-chl-ra", "0"},
		{"sec-ch-ua-mobile", "?0"},
		{"accept", "*/*"},
		{"origin", "https://challenges.cloudflare.com"},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "cors"},
		{"sec-fetch-dest", "empty"},
		{"sec-fetch-storage-access", "active"},
		{"referer", refer},
		{"accept-encoding", "gzip, deflate, br, zstd"},
		{"accept-language", r.identity.AcceptLanguage},
		{"cookie", ""},
		{"priority", "u=1, i"},
	}

	turnstileFlowResponse, err := r.post(ctx, secondFlowURL, headers, turnstileFlowRequestBody)
	if err != nil {
		return "", err
	}
	return turnstileFlowResponse.text(), nil
}

// getStatus probes statusURL and returns its cf-chl-request-receipt header
// (`get_status`).
//
// The header is empty when absent. A failed request, or a status of 0 (the proxy
// failed), is sent once more; a second one ends the run, and so does a canceled
// run.
func (r *cloudflareRun) getStatus(ctx context.Context, statusURL string) (string, error) {
	headers := [][2]string{
		{"cache-control", "max-age=0"},
		{"user-agent", r.identity.UserAgent},
		{"accept", "*/*"},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "cors"},
		{"sec-fetch-dest", "empty"},
		{"accept-encoding", "gzip, deflate, br, zstd"},
		{"accept-language", r.identity.AcceptLanguage},
		{"priority", "u=1, i"},
	}

	for attempt := range 2 {
		statusResponse, err := r.get(ctx, statusURL, headers)
		if err != nil {
			if attempt == 0 && ctx.Err() == nil {
				r.logger().DebugContext(ctx, "retrying a failed cloudflare probe", "error", err)
				continue
			}
			return "", err
		}
		if statusResponse.status == 0 {
			r.logger().DebugContext(ctx, "the status probe answered status 0", "body", statusResponse.text())
			continue
		}
		receipt, _ := statusResponse.header("cf-chl-request-receipt")
		return receipt, nil
	}
	// The second attempt answered status 0.
	return "", proxyError("GET", statusURL)
}

// getPng fetches the probe image, and reads its Server-Timing desc (`get_png`).
// It returns the image as base64.
//
// A failed request is sent once more, unless the run was canceled; a status of 0
// is not checked. An empty body, or one that is not a PNG, ends the run.
func (r *cloudflareRun) getPng(
	ctx context.Context, pngURL, referer string,
) (pngBase64, serverTimingDescription string, err error) {
	headers := [][2]string{
		{"sec-ch-ua-platform", `"Windows"`},
		{"user-agent", r.identity.UserAgent},
		{"sec-ch-ua", r.identity.SecChUa},
		{"sec-ch-ua-mobile", "?0"},
		{"accept", "image/jxl,image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8"},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "no-cors"},
		{"sec-fetch-dest", "image"},
		{"sec-fetch-storage-access", "active"},
		{"referer", referer},
		{"accept-encoding", "gzip, deflate, br, zstd"},
		{"accept-language", r.identity.AcceptLanguage},
		{"priority", "i"},
	}

	pngResponse, err := r.get(ctx, pngURL, headers)
	if err != nil && ctx.Err() == nil {
		r.logger().DebugContext(ctx, "retrying a failed cloudflare probe", "error", err)
		pngResponse, err = r.get(ctx, pngURL, headers)
	}
	if err != nil {
		return "", "", err
	}

	if len(pngResponse.body) == 0 {
		return "", "", fmt.Errorf("%w: the probe image is empty", ErrCloudflare)
	}
	contentType, _ := pngResponse.header("content-type")
	contentType, _, _ = strings.Cut(contentType, ";")
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	if contentType != "image/png" {
		return "", "", fmt.Errorf("%w: the probe image is %q, not a PNG", ErrCloudflare, contentType)
	}

	serverTiming, _ := pngResponse.header("server-timing")
	if match := serverTimingDesc.FindStringSubmatch(serverTiming); match != nil {
		serverTimingDescription = match[1]
	}
	return base64.StdEncoding.EncodeToString(pngResponse.body), serverTimingDescription, nil
}

// get_iframe_token is not ported: the reference flow never calls it.

// getOkToken probes tokenURL and returns its cf-chl-peek header
// (`get_ok_token`).
//
// A failed request or a missing header gives an empty string, and the flow goes
// on without it. A canceled run ends here rather than going on as if the probe
// had failed.
func (r *cloudflareRun) getOkToken(ctx context.Context, tokenURL string) (string, error) {
	headers := [][2]string{
		{"pragma", "no-cache"},
		{"cache-control", "no-cache"},
		{"sec-ch-ua-platform", `"Windows"`},
		{"user-agent", r.identity.UserAgent},
		{"sec-ch-ua", r.identity.SecChUa},
		{"sec-ch-ua-mobile", "?0"},
		{"accept", "*/*"},
		{"origin", "https://challenges.cloudflare.com"},
		{"sec-fetch-site", "same-site"},
		{"sec-fetch-mode", "cors"},
		{"sec-fetch-dest", "empty"},
		{"accept-encoding", "gzip, deflate, br, zstd"},
		{"accept-language", r.identity.AcceptLanguage},
		{"priority", "u=1, i"},
	}
	tokenResponse, err := r.get(ctx, tokenURL, headers)
	if err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		r.logger().DebugContext(ctx, "the token probe failed, going on without its token", "error", err)
		return "", nil
	}

	peekToken, sent := tokenResponse.header("cf-chl-peek")
	if !sent {
		r.logger().DebugContext(ctx, "the token probe has no cf-chl-peek header", "status", tokenResponse.status)
		return "", nil
	}
	return strings.TrimSpace(peekToken), nil
}

// postBigArrayPayload posts step 6's payload and returns the reply
// (`post_big_array_payload`).
//
// Unlike the other Turnstile posts, this one carries no Cookie header, as in the
// reference flow.
func (r *cloudflareRun) postBigArrayPayload(
	ctx context.Context, bigArrayURL, encodePayload, turnstileCH, referer string,
) (string, error) {
	// Base64 is only how the service hands it over; the post carries the bytes.
	bigArrayRequestBody, err := b64decode(encodePayload, "the big-array payload")
	if err != nil {
		return "", err
	}
	headers := [][2]string{
		{"content-length", strconv.Itoa(len(bigArrayRequestBody))},
		{"sec-ch-ua-platform", `"Windows"`},
		{"user-agent", r.identity.UserAgent},
		{"sec-ch-ua", r.identity.SecChUa},
		{"content-type", "application/octet-stream"},
		{"cf-chl", turnstileCH},
		{"cf-chl-ra", "0"},
		{"sec-ch-ua-mobile", "?0"},
		{"accept", "*/*"},
		{"origin", "https://challenges.cloudflare.com"},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "cors"},
		{"sec-fetch-dest", "empty"},
		{"sec-fetch-storage-access", "active"},
		{"referer", referer},
		{"accept-encoding", "gzip, deflate, br, zstd"},
		{"accept-language", r.identity.AcceptLanguage},
		{"priority", "u=1, i"},
	}

	bigArrayResponse, err := r.post(ctx, bigArrayURL, headers, bigArrayRequestBody)
	if err != nil {
		return "", err
	}
	return bigArrayResponse.text(), nil
}

// postClickArrayPayload posts step 7's payload and returns the reply
// (`post_click_array_payload`).
func (r *cloudflareRun) postClickArrayPayload(
	ctx context.Context, clickArrayURL, clickEncodePayload, turnstileCH, referer string,
) (string, error) {
	// Step 7 has already encoded it; the post carries the bytes, not the base64
	// text.
	clickArrayRequestBody, err := b64decode(clickEncodePayload, "the click payload")
	if err != nil {
		return "", err
	}
	headers := [][2]string{
		{"content-length", strconv.Itoa(len(clickArrayRequestBody))},
		{"sec-ch-ua-platform", `"Windows"`},
		{"user-agent", r.identity.UserAgent},
		{"sec-ch-ua", r.identity.SecChUa},
		{"content-type", "application/octet-stream"},
		{"cf-chl", turnstileCH},
		{"cf-chl-ra", "0"},
		{"sec-ch-ua-mobile", "?0"},
		{"accept", "*/*"},
		{"origin", "https://challenges.cloudflare.com"},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "cors"},
		{"sec-fetch-dest", "empty"},
		{"sec-fetch-storage-access", "active"},
		{"referer", referer},
		{"accept-encoding", "gzip, deflate, br, zstd"},
		{"accept-language", r.identity.AcceptLanguage},
		{"cookie", ""},
		{"priority", "u=1, i"},
	}

	clickArrayResponse, err := r.post(ctx, clickArrayURL, headers, clickArrayRequestBody)
	if err != nil {
		return "", err
	}
	return clickArrayResponse.text(), nil
}

// postSmallArrayPayload posts step 8's payload and returns the reply
// (`post_small_array_payload`).
func (r *cloudflareRun) postSmallArrayPayload(
	ctx context.Context, firstFlowURL, smallEncodePayload, cH, domain, domainFull string,
) (string, error) {
	// Step 8 has put the final token in and encoded it; the post carries the
	// bytes.
	smallArrayRequestBody, err := b64decode(smallEncodePayload, "the small-array payload")
	if err != nil {
		return "", err
	}
	headers := [][2]string{
		{"content-length", strconv.Itoa(len(smallArrayRequestBody))},
		{"sec-ch-ua-full-version-list", r.identity.SecChUaFullVersionList},
		{"sec-ch-ua-platform", `"Windows"`},
		{"sec-ch-ua", r.identity.SecChUa},
		{"sec-ch-ua-bitness", `"64"`},
		{"cf-chl-ra", "0"},
		{"sec-ch-ua-mobile", "?0"},
		{"sec-ch-ua-model", `""`},
		{"sec-ch-ua-arch", `"x86"`},
		{"sec-ch-ua-full-version", r.identity.SecChUaFullVersion},
		{"user-agent", r.identity.UserAgent},
		{"content-type", "application/octet-stream"},
		{"cf-chl", cH},
		{"sec-ch-ua-platform-version", r.identity.SecChUaPlatformVersion},
		{"accept", "*/*"},
		{"origin", domain},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "cors"},
		{"sec-fetch-dest", "empty"},
		{"referer", domainFull},
		{"accept-encoding", "gzip, deflate, br, zstd"},
		{"accept-language", r.identity.AcceptLanguage},
		{"cookie", ""},
		{"priority", "u=1, i"},
	}

	smallArrayResponse, err := r.post(ctx, firstFlowURL, headers, smallArrayRequestBody)
	if err != nil {
		return "", err
	}
	return smallArrayResponse.text(), nil
}

// refererOf is the referer of the final form before its token: the page address
// as `urlsplit(domain_full)._replace(path=path or "/", fragment="").geturl()`
// writes a usual one, the scheme lowercased, the fragment and an empty query
// dropped.
func refererOf(domainFull string) string {
	referer := withoutFragment(domainFull)
	scheme, rest, found := strings.Cut(referer, "://")
	if !found {
		return referer
	}
	return strings.ToLower(scheme) + "://" + rest
}

// sendHash posts the final form back to the page (`send_hash`).
//
// The form goes as a document navigation, with the challenge token of cUPMDTk in
// its referer. It returns the session's cookies for the page and the response
// body: for a redirect, its headers as a JSON object; for a body that is still
// zstd, the text it decompresses to. When the page answers with a precursor
// challenge, the cookies are nil and the body is that challenge page, for one
// more round.
func (r *cloudflareRun) sendHash(
	ctx context.Context, domainFull, sendData, domain, cUPMDTk string,
) (cookies map[string]string, responseBody string, err error) {
	token := challengeToken.FindString(cUPMDTk)
	if token == "" {
		return nil, "", pageError("`cUPMDTk` holds no challenge token")
	}
	if token == "__cf_chl_tk=" {
		return nil, "", pageError("the challenge token in `cUPMDTk` is empty")
	}

	referer := refererOf(domainFull)
	// Joined with "&" once the address holds a "=", and with "?" otherwise.
	if strings.Contains(referer, "=") {
		referer += "&" + token
	} else {
		referer += "?" + token
	}

	hashRequestBody := []byte(sendData)
	headers := [][2]string{
		{"content-length", strconv.Itoa(len(hashRequestBody))},
		{"cache-control", "max-age=0"},
		{"sec-ch-ua", r.identity.SecChUa},
		{"sec-ch-ua-mobile", "?0"},
		{"sec-ch-ua-full-version", r.identity.SecChUaFullVersion},
		{"sec-ch-ua-arch", `"x86"`},
		{"sec-ch-ua-platform", `"Windows"`},
		{"sec-ch-ua-platform-version", r.identity.SecChUaPlatformVersion},
		{"sec-ch-ua-model", `""`},
		{"sec-ch-ua-bitness", `"64"`},
		{"sec-ch-ua-full-version-list", r.identity.SecChUaFullVersionList},
		{"origin", domain},
		{"content-type", "application/x-www-form-urlencoded"},
		{"upgrade-insecure-requests", "1"},
		{"user-agent", r.identity.UserAgent},
		{"accept", "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp," +
			"image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7"},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "navigate"},
		{"sec-fetch-user", "?1"},
		{"sec-fetch-dest", "document"},
		{"referer", referer},
		{"accept-encoding", "gzip, deflate, br, zstd"},
		{"accept-language", r.identity.AcceptLanguage},
		{"cookie", ""},
		{"priority", "u=0, i"},
	}

	hashResponse, err := r.post(ctx, domainFull, headers, hashRequestBody)
	if err != nil {
		return nil, "", err
	}

	if hashResponse.status == 403 {
		hashResponseText := hashResponse.text()
		// The challenge page came back: the form was not accepted.
		if strings.Contains(hashResponseText, "Just a moment...") {
			if strings.Contains(hashResponseText, "precursor_interstitial") {
				return nil, hashResponseText, nil
			}
			return nil, "", fmt.Errorf(
				"%w: the 5-second challenge was not cleared: the submission came back as the challenge page",
				ErrCloudflare)
		}
	}

	if hashResponse.status == 302 {
		if responseBody, err = headersJSON(hashResponse.headers); err != nil {
			return nil, "", fmt.Errorf("%w: writing the redirect's headers: %w", ErrCloudflare, err)
		}
	} else {
		// lkrequest has already decompressed a body that Content-Encoding
		// declares, so this only decodes one the server compressed with zstd
		// without saying so. Any other body is not zstd, and is read as text.
		decodedHashBody, isZstd := readZstdFrames(hashResponse.body)
		switch {
		case !isZstd || len(decodedHashBody) == 0:
			responseBody = hashResponse.text()
		case !utf8.Valid(decodedHashBody):
			return nil, "", fmt.Errorf("%w: the response to the final form is zstd, but not UTF-8", ErrCloudflare)
		default:
			responseBody = string(decodedHashBody)
		}
	}

	cookies, err = r.cookies(domainFull)
	if err != nil {
		return nil, "", err
	}
	return cookies, responseBody, nil
}

// headersJSON writes response headers as the reference flow does:
// `json.dumps(headers.to_dict(), ensure_ascii=False, separators=(",", ":"))`.
//
// lkrequest's `to_dict()` names each header once, in lowercase and in the order
// it first appears, with its last value; a value that is not visible ASCII reads
// as an empty string.
func headersJSON(headers [][2]string) (string, error) {
	var names []string
	values := make(map[string]string, len(headers))
	for _, header := range headers {
		if _, seen := values[header[0]]; !seen {
			names = append(names, header[0])
		}
		values[header[0]] = asciiHeader(header[1])
	}

	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	// write appends text as a JSON string, without the line break Encode adds.
	write := func(text string) error {
		if err := encoder.Encode(text); err != nil {
			return err
		}
		out.Truncate(out.Len() - 1)
		return nil
	}
	out.WriteByte('{')
	for index, name := range names {
		if index > 0 {
			out.WriteByte(',')
		}
		if err := write(name); err != nil {
			return "", err
		}
		out.WriteByte(':')
		if err := write(values[name]); err != nil {
			return "", err
		}
	}
	out.WriteByte('}')
	return out.String(), nil
}

// readZstdFrames is the body decompressed as the reference flow's
// `ZstdDecompressor().stream_reader(body, read_across_frames=True).read()` does
// it, and false when it is not zstd.
//
// Frames are decoded one after another, and a body that ends inside a frame
// gives the blocks decoded up to there.
func readZstdFrames(body []byte) ([]byte, bool) {
	reader, err := zstd.NewReader(bytes.NewReader(body), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, false
	}
	defer reader.Close()
	var decoded bytes.Buffer
	if _, err := io.Copy(&decoded, reader); err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, false
	}
	return decoded.Bytes(), true
}

// sleepFor waits for delay, or until ctx ends.
func sleepFor(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// solveNormalChallenge clears a challenge page (`solve_normal_challenge`).
//
// A round, in order:
//
//  1. Read `window._cf_chl_opt` and the addresses the page holds
//     (scrape5sFirstPage).
//  2. Load the challenge script; step 2 reads it (get5sScript).
//  3. Post step 2's payload; step 3 reads the reply (get5sFirstFlow). When step
//     3 names no Turnstile page, step 8 runs on its own. When it names one,
//     steps 4 to 8 work through it as for a standalone Turnstile, with waits
//     before steps 7 and 8 that count from the start of the round.
//  4. Post step 8's payload; step 9 reads the reply and builds the final form
//     (postSmallArrayPayload).
//  5. Post the form back to the page (sendHash). The session then holds the
//     clearance cookies, unless the page answers with a precursor challenge:
//     then a second round runs on that page, and a second precursor challenge
//     ends the run.
//
// When step 2 refuses the browser, step 1 is asked for a new one before the
// error is returned, as the reference flow does.
func (r *cloudflareRun) solveNormalChallenge(
	ctx context.Context, page, domainFull, domain string,
) (*CloudflareClearance, error) {
	currentPage := page
	for challengeRound := range 2 {
		totalStarted := time.Now()
		mainBody, err := scrape5sFirstPage(currentPage, domainFull)
		if err != nil {
			return nil, err
		}
		scriptURL := domain + mainBody.URL

		firstScriptText, err := r.get5sScript(ctx, scriptURL, mainBody.ConcatHistoryReplaceState)
		if err != nil {
			return nil, err
		}
		script5s, err := r.postToEz(ctx, &ezcapsolver.CloudflareTask{
			Step:               ezcapsolver.CloudflareStepFirstScript,
			SecChUaFullVersion: r.identity.SecChUaFullVersion,
			WebsiteURL:         domainFull,
			FirstScriptText:    firstScriptText,
			MainBody:           mainBody,
		})
		if hasErrorCode(err, "Cloudflare_UA_NOT_SUPPORTED") {
			if err := r.renewBrowser(ctx); err != nil {
				return nil, err
			}
		}
		if err != nil {
			return nil, err
		}
		if err := script5s.required("payload", "first_flow_url", "encodePayload"); err != nil {
			return nil, err
		}

		firstFlow5s, err := r.get5sFirstFlow(
			ctx, script5s.FirstFlowURL, script5s.EncodePayload, mainBody.CH, domain, domainFull)
		if err != nil {
			return nil, err
		}

		firstFlowData5s, err := r.postToEz(ctx, &ezcapsolver.CloudflareTask{
			Step:                 ezcapsolver.CloudflareStepFirstFlow,
			FirstFlow5s:          firstFlow5s,
			WebsiteURL:           domainFull,
			Script5sPayload:      script5s.Payload,
			Script5sFirstFlowURL: script5s.FirstFlowURL,
			MainBody:             mainBody,
		})
		if err != nil {
			return nil, err
		}
		if err := firstFlowData5s.required("payload", "turnPageUrl"); err != nil {
			return nil, err
		}

		var smallEncodePayload *cloudflareAnswer
		if firstFlowData5s.TurnPageURL == "" {
			// The page embeds no Turnstile: step 8 runs on what steps 2 and 3
			// returned.
			smallEncodePayload, err = r.postToEz(ctx, &ezcapsolver.CloudflareTask{
				Step:                   ezcapsolver.CloudflareStepSmallFlow,
				FirstFlowData5sPayload: firstFlowData5s.Payload,
				Script5sPayload:        script5s.Payload,
			})
			if err != nil {
				return nil, err
			}
		} else {
			turnstilePage, err := r.getTurnstilePage(ctx, firstFlowData5s.TurnPageURL, domainFull)
			if err != nil {
				return nil, err
			}

			turnstileScriptAnswer, err := r.postToEz(ctx, &ezcapsolver.CloudflareTask{
				Step:                       ezcapsolver.CloudflareStepTurnstileScript,
				TurnstilePage:              turnstilePage,
				WebsiteURL:                 domainFull,
				FirstFlowData5sPayload:     firstFlowData5s.Payload,
				FirstFlowData5sTurnPageURL: firstFlowData5s.TurnPageURL,
				MainBody:                   mainBody,
			})
			if err != nil {
				return nil, err
			}
			turnstileScript, err := turnstileScriptAnswer.turnstileScript()
			if err != nil {
				return nil, err
			}

			turnstileFirstFlow, err := r.getTurnstileFirstFlow(
				ctx, turnstileScript.SecondFlowURL, turnstileScript.EncodePayload,
				turnstileScript.TurnstileCH, firstFlowData5s.TurnPageURL)
			if err != nil {
				return nil, err
			}

			turnstileFirstFlowData, err := r.postToEz(ctx, &ezcapsolver.CloudflareTask{
				Step:                       ezcapsolver.CloudflareStepTurnstileFirstFlow,
				WebsiteURL:                 domainFull,
				TurnstileFirstFlow:         turnstileFirstFlow,
				FirstFlowData5sTurnPageURL: firstFlowData5s.TurnPageURL,
				TurnstileScript:            turnstileScript,
			})
			if err != nil {
				return nil, err
			}
			if err := turnstileFirstFlowData.required("payload", "token_url", "status_url", "png_url"); err != nil {
				return nil, err
			}

			status, err := r.getStatus(ctx, turnstileFirstFlowData.StatusURL)
			if err != nil {
				return nil, err
			}
			pngBase64, serverTimingDescription, err := r.getPng(
				ctx, turnstileFirstFlowData.PngURL, firstFlowData5s.TurnPageURL)
			if err != nil {
				return nil, err
			}

			okToken, err := r.getOkToken(ctx, turnstileFirstFlowData.TokenURL)
			if err != nil {
				return nil, err
			}

			bigArrayPayload, err := r.postToEz(ctx, &ezcapsolver.CloudflareTask{
				Step:                          ezcapsolver.CloudflareStepBigArrayPayload,
				TurnstileFirstFlowDataPayload: turnstileFirstFlowData.Payload,
				PngBase64:                     pngBase64,
				ServerTimingDesc:              serverTimingDescription,
				OkToken:                       ezcapsolver.Ptr(okToken),
				Status:                        status,
				TurnstileScriptPayload:        turnstileScript.Payload,
			})
			if err != nil {
				return nil, err
			}
			if err := bigArrayPayload.required("payload", "encodePayload"); err != nil {
				return nil, err
			}

			bigArrayResponse, err := r.postBigArrayPayload(
				ctx, turnstileScript.SecondFlowURL, bigArrayPayload.EncodePayload,
				turnstileScript.TurnstileCH, firstFlowData5s.TurnPageURL)
			if err != nil {
				return nil, err
			}

			// A reply of at least 12000 characters asks for a click (step 7).
			isClick := utf8.RuneCountInString(bigArrayResponse) >= 12000
			if isClick {
				r.logger().DebugContext(ctx, "the big-array reply asks for a click")
				if err := sleepFor(ctx, randint(900, 1000)); err != nil {
					return nil, err
				}
				clickEncodePayload, err := r.postToEz(ctx, &ezcapsolver.CloudflareTask{
					Step:                       ezcapsolver.CloudflareStepClickPayload,
					BigArrayResponse:           bigArrayResponse,
					BigArrayPayload:            bigArrayPayload.Payload,
					FirstFlowData5sTurnPageURL: firstFlowData5s.TurnPageURL,
					TurnstileScript:            turnstileScript,
				})
				if err != nil {
					return nil, err
				}
				if err := clickEncodePayload.required("encodePayload"); err != nil {
					return nil, err
				}

				clickArrayResponse, err := r.postClickArrayPayload(
					ctx, turnstileScript.SecondFlowURL, clickEncodePayload.EncodePayload,
					turnstileScript.TurnstileCH, firstFlowData5s.TurnPageURL)
				if err != nil {
					return nil, err
				}

				// The reply to the click payload stands in for the big-array one at
				// step 8.
				bigArrayResponse = clickArrayResponse
				// Step 8 waits for 4 seconds from the start of the round to have
				// passed.
				if elapsed := time.Since(totalStarted); elapsed < 4000*time.Millisecond {
					if err := sleepFor(ctx, 4000*time.Millisecond-elapsed); err != nil {
						return nil, err
					}
				}
			} else {
				// Step 8 waits for 3 seconds from the start of the round to have
				// passed, and 30 to 50 milliseconds more.
				if elapsed := time.Since(totalStarted); elapsed < 3000*time.Millisecond {
					if err := sleepFor(ctx, 3000*time.Millisecond-elapsed); err != nil {
						return nil, err
					}
				}
				if err := sleepFor(ctx, randint(30, 50)); err != nil {
					return nil, err
				}
			}

			smallEncodePayload, err = r.postToEz(ctx, &ezcapsolver.CloudflareTask{
				Step:                   ezcapsolver.CloudflareStepSmallFlow,
				SmallFlow:              bigArrayResponse,
				FirstFlowData5sPayload: firstFlowData5s.Payload,
				Script5sPayload:        script5s.Payload,
				TurnstileScriptPayload: turnstileScript.Payload,
				BigArrayPayload:        bigArrayPayload.Payload,
				IsClick:                ezcapsolver.Ptr(isClick),
			})
			if err != nil {
				return nil, err
			}
		}
		if err := smallEncodePayload.required("encodePayload"); err != nil {
			return nil, err
		}

		smallArrayResponse, err := r.postSmallArrayPayload(
			ctx, script5s.FirstFlowURL, smallEncodePayload.EncodePayload, mainBody.CH, domain, domainFull)
		if err != nil {
			return nil, err
		}

		sendData, err := r.postToEz(ctx, &ezcapsolver.CloudflareTask{
			Step:               ezcapsolver.CloudflareStepFinalSubmit,
			SmallArrayResponse: smallArrayResponse,
			Script5sPayload:    script5s.Payload,
			MainBody:           mainBody,
		})
		if err != nil {
			return nil, err
		}
		if err := sendData.required("encodePayload"); err != nil {
			return nil, err
		}

		cookies, responseBody, err := r.sendHash(
			ctx, domainFull, sendData.EncodePayload, domain, mainBody.CUPMDTk)
		if err != nil {
			return nil, err
		}

		if cookies != nil {
			return &CloudflareClearance{Cookies: cookies, Body: responseBody, Browser: *r.identity}, nil
		}
		if challengeRound == 0 {
			r.logger().InfoContext(ctx, "the challenge page came back as a precursor challenge; solving it too")
			currentPage = responseBody
		}
	}
	return nil, fmt.Errorf(
		"%w: the 5-second challenge was not cleared: the precursor challenge came back again", ErrCloudflare)
}

// SolveTurnstileChallenge gets the token of a standalone Cloudflare Turnstile
// widget, through your session (`solve_turnstile`).
//
// Build session as for [Cloudflare.SolveChallenge]. Step 10 names the Turnstile
// version the widget's page address is built from, and steps 4 to 8 work through
// the widget, loading and posting what each one names through session. Step 8
// returns the token. Pass an empty action or cdata when the widget sets none.
//
// Every step is a CloudFlareTaskProxyless task on the synchronous endpoint, so a
// run costs 4 tasks, or 5 when Cloudflare asks for a click. Steps 1 and 10 are
// asked once per Cloudflare value and their answers kept for later runs. Step 4
// answering Cloudflare_TURNSTILE_VERSION_NOT_SUPPORTED means the service has
// retired that version: step 10 is asked for a new one at once and the error is
// returned; the next run loads the widget at the new version. Any other error,
// Cloudflare_UA_NOT_SUPPORTED included, is returned as it is.
//
// Submit the token with the headers of [CloudflareTurnstileToken.Browser].
//
// Errors match [ErrCloudflare] when the run cannot go on: a step answer missing
// what the next step needs; and [ErrCloudflareBrowserRequest] when a request
// through session fails. An API call fails with the error the client returned,
// as from [ezcapsolver.EzCapSolverClient.SyncSolveCloudFlareTaskProxyless].
// Canceling ctx ends the run.
func (c *Cloudflare) SolveTurnstileChallenge(
	ctx context.Context, session *lkrequest.Session, websiteURL, websiteKey, action, cdata string,
) (*CloudflareTurnstileToken, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	if session == nil {
		return nil, fmt.Errorf("%w: a session is required", ErrCloudflare)
	}
	identity, err := c.keptBrowser(ctx)
	if err != nil {
		return nil, err
	}
	nowVersion, err := c.keptTurnstileVersion(ctx)
	if err != nil {
		return nil, err
	}
	run := &cloudflareRun{Cloudflare: c, session: session, identity: identity}
	token, err := run.solveTurnstileChallenge(ctx, websiteURL, websiteKey, action, cdata, nowVersion)
	if err != nil {
		return nil, err
	}
	c.logger().InfoContext(ctx, "cloudflare turnstile token issued")
	return &CloudflareTurnstileToken{Token: token, Browser: *identity}, nil
}

// solveTurnstileChallenge works through a standalone widget at nowVersion and
// returns its token (`solve_turnstile_challenge`).
//
// In order:
//
//  1. Load the Turnstile page; step 4 reads it (getTurnstilePage).
//  2. Post step 4's payload; step 5 reads the reply and names three probe
//     addresses (getTurnstileFirstFlow).
//  3. Probe the three addresses; step 6 builds the big-array payload from what
//     they return (getStatus, getPng, getOkToken).
//  4. Post the big-array payload (postBigArrayPayload). A reply of at least
//     12000 characters asks for a click: a second later, step 7 builds the click
//     payload, and the reply to posting it replaces the first one
//     (postClickArrayPayload).
//  5. Step 8 reads the reply and returns the token.
//
// When step 4 refuses the Turnstile version, step 10 is asked for a new one
// before the error is returned, as the reference flow does.
func (r *cloudflareRun) solveTurnstileChallenge(
	ctx context.Context, websiteURL, websiteKey, action, cdata string, nowVersion *string,
) (string, error) {
	domainFull := fixURLPath(websiteURL)
	turnstileURL := "https://challenges.cloudflare.com/cdn-cgi/challenge-platform/h/" + *nowVersion +
		"/turnstile/f/av0/rch/" + genTurnstileRandomValue() + "/" + websiteKey +
		"/light/fbE/new/normal?lang=auto"

	turnstilePage, err := r.getTurnstilePage(ctx, turnstileURL, domainFull)
	if err != nil {
		return "", err
	}

	turnstileScriptAnswer, err := r.postToEz(ctx, &ezcapsolver.CloudflareTask{
		Step:                       ezcapsolver.CloudflareStepTurnstileScript,
		TurnstilePage:              turnstilePage,
		WebsiteURL:                 domainFull,
		FirstFlowData5sTurnPageURL: turnstileURL,
		Action:                     ezcapsolver.Ptr(action),
		Cdata:                      ezcapsolver.Ptr(cdata),
	})
	if hasErrorCode(err, "Cloudflare_TURNSTILE_VERSION_NOT_SUPPORTED") {
		if err := r.renewTurnstileVersion(ctx, nowVersion); err != nil {
			return "", err
		}
	}
	if err != nil {
		return "", err
	}
	turnstileScript, err := turnstileScriptAnswer.turnstileScript()
	if err != nil {
		return "", err
	}

	turnstileFirstFlow, err := r.getTurnstileFirstFlow(
		ctx, turnstileScript.SecondFlowURL, turnstileScript.EncodePayload,
		turnstileScript.TurnstileCH, turnstileURL)
	if err != nil {
		return "", err
	}

	turnstileFirstFlowData, err := r.postToEz(ctx, &ezcapsolver.CloudflareTask{
		Step:                       ezcapsolver.CloudflareStepTurnstileFirstFlow,
		WebsiteURL:                 domainFull,
		TurnstileFirstFlow:         turnstileFirstFlow,
		FirstFlowData5sTurnPageURL: turnstileURL,
		TurnstileScript:            turnstileScript,
	})
	if err != nil {
		return "", err
	}
	if err := turnstileFirstFlowData.required("payload", "token_url", "status_url", "png_url"); err != nil {
		return "", err
	}

	status, err := r.getStatus(ctx, turnstileFirstFlowData.StatusURL)
	if err != nil {
		return "", err
	}
	pngBase64, serverTimingDescription, err := r.getPng(ctx, turnstileFirstFlowData.PngURL, turnstileURL)
	if err != nil {
		return "", err
	}

	okToken, err := r.getOkToken(ctx, turnstileFirstFlowData.TokenURL)
	if err != nil {
		return "", err
	}

	bigArrayPayload, err := r.postToEz(ctx, &ezcapsolver.CloudflareTask{
		Step:                          ezcapsolver.CloudflareStepBigArrayPayload,
		TurnstileFirstFlowDataPayload: turnstileFirstFlowData.Payload,
		PngBase64:                     pngBase64,
		ServerTimingDesc:              serverTimingDescription,
		OkToken:                       ezcapsolver.Ptr(okToken),
		Status:                        status,
		TurnstileScriptPayload:        turnstileScript.Payload,
	})
	if err != nil {
		return "", err
	}
	if err := bigArrayPayload.required("payload", "encodePayload"); err != nil {
		return "", err
	}

	bigArrayResponse, err := r.postBigArrayPayload(
		ctx, turnstileScript.SecondFlowURL, bigArrayPayload.EncodePayload,
		turnstileScript.TurnstileCH, turnstileURL)
	if err != nil {
		return "", err
	}

	// A reply of at least 12000 characters asks for a click (step 7).
	isClick := utf8.RuneCountInString(bigArrayResponse) >= 12000
	if isClick {
		r.logger().DebugContext(ctx, "the big-array reply asks for a click")
		if err := sleepFor(ctx, time.Second); err != nil {
			return "", err
		}
		clickEncodePayload, err := r.postToEz(ctx, &ezcapsolver.CloudflareTask{
			Step:                       ezcapsolver.CloudflareStepClickPayload,
			BigArrayResponse:           bigArrayResponse,
			BigArrayPayload:            bigArrayPayload.Payload,
			FirstFlowData5sTurnPageURL: turnstileURL,
			TurnstileScript:            turnstileScript,
		})
		if err != nil {
			return "", err
		}
		if err := clickEncodePayload.required("encodePayload"); err != nil {
			return "", err
		}

		clickArrayResponse, err := r.postClickArrayPayload(
			ctx, turnstileScript.SecondFlowURL, clickEncodePayload.EncodePayload,
			turnstileScript.TurnstileCH, turnstileURL)
		if err != nil {
			return "", err
		}

		// The reply to the click payload stands in for the big-array one at step 8.
		bigArrayResponse = clickArrayResponse
	}

	tokenSolution, err := r.postToEz(ctx, &ezcapsolver.CloudflareTask{
		Step:                   ezcapsolver.CloudflareStepSmallFlow,
		SmallFlow:              bigArrayResponse,
		TurnstileScriptPayload: turnstileScript.Payload,
		BigArrayPayload:        bigArrayPayload.Payload,
		IsClick:                ezcapsolver.Ptr(isClick),
	})
	if err != nil {
		return "", err
	}
	if err := tokenSolution.required("encodePayload"); err != nil {
		return "", err
	}
	return tokenSolution.EncodePayload, nil
}
