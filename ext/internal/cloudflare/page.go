package cloudflare

// Telling the Cloudflare challenges apart, and reading what each one needs.
//
// Every rule here follows the reference flow (CloudFlare.py), whose function
// names the doc comments cite.

import (
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/EZXLabs/ezcapsolver-go"
)

const (
	// challengeMarker is text only a challenge page carries.
	challengeMarker = "cf_chl_rt_tk"
	// jsdMarker is text only a JSD or precursor page carries.
	jsdMarker = "__CF$cv$params="
	// precursorMarker tells a precursor page from a JSD one.
	precursorMarker = "/scripts/precursor"
	// jsdParamsStart is where the JSD parameters object starts.
	jsdParamsStart = "window.__CF$cv$params={"
	// emptyChallengeToken is a challenge token pair without a value.
	emptyChallengeToken = "__cf_chl_tk="
)

// requiredOptions are the options a challenge page must carry, each as a
// non-empty string.
var requiredOptions = [...]string{
	"cvId", "cZone", "cType", "cRay", "cH", "cUPMDTk", "cFPWv", "cITimeS", "fa", "md", "mdrd",
}

var (
	// optionsStart is the assignment of the challenge page's options object.
	optionsStart = pattern(`window\s*\.\s*_cf_chl_opt\s*=\s*`)
	// scriptURL is the challenge script address the page loads, as
	// `.src = '…'`.
	scriptURL = pattern(`\.\s*src\s*=\s*(` + jsString + `)`)
	// historyPath is the path the page rewrites its address to while the
	// challenge runs.
	historyPath = pattern(
		`\bhistory\s*\.\s*replaceState\s*\(\s*null\s*,\s*null\s*,\s*(` + jsString + `)`)
	// challengeTokenPair is the challenge token inside `cUPMDTk`.
	challengeTokenPair = pattern(`__cf_chl_tk=[^` + spaceChars + `&]*`)
)

// PageKind is which Cloudflare challenge a page carries.
type PageKind int

const (
	// Plain is a page without a challenge this workflow handles.
	Plain PageKind = iota
	// Challenge is a challenge page (managed).
	Challenge
	// JSD is a JSD challenge.
	JSD
	// Precursor is the precursor variant of the JSD challenge.
	Precursor
)

// Classify tells which challenge a page carries, checking the challenge page
// marker first as `solve_cloudflare_challenge` does.
func Classify(page string) PageKind {
	switch {
	case strings.Contains(page, challengeMarker):
		return Challenge
	case !strings.Contains(page, jsdMarker):
		return Plain
	case strings.Contains(page, precursorMarker):
		return Precursor
	default:
		return JSD
	}
}

// ParseChallengePage reads a challenge page into the main_body the steps take,
// like `scrape_5s_first_page`.
//
// origin is the page's `scheme://host[:port]`; the history path is appended to
// it.
func ParseChallengePage(page, origin string) (ezcapsolver.CloudflareMainBody, error) {
	if !strings.Contains(page, challengeMarker) {
		return ezcapsolver.CloudflareMainBody{}, pageError("no 5-second challenge found")
	}
	start := optionsStart.FindStringIndex(page)
	if start == nil {
		return ezcapsolver.CloudflareMainBody{}, pageError("`window._cf_chl_opt` not found")
	}
	script, _, _ := strings.Cut(page[start[1]:], "</script>")

	end, closed := objectEnd(script)
	if !closed {
		return ezcapsolver.CloudflareMainBody{}, pageError("`window._cf_chl_opt` is not a closed object")
	}
	options, err := parseJSON5(script[:end])
	if err != nil {
		return ezcapsolver.CloudflareMainBody{}, pageError(
			fmt.Sprintf("`window._cf_chl_opt` is not a static object: %v", err))
	}
	if continuesExpression(script[end:]) {
		return ezcapsolver.CloudflareMainBody{}, pageError(
			"`window._cf_chl_opt` is part of an expression, not a static object")
	}
	for _, key := range requiredOptions {
		if _, err := requiredOption(options, key); err != nil {
			return ezcapsolver.CloudflareMainBody{}, err
		}
	}

	address, err := readAddress(scriptURL, script, end, "challenge script address")
	if err != nil {
		return ezcapsolver.CloudflareMainBody{}, err
	}
	history, err := readAddress(historyPath, script, end, "history path")
	if err != nil {
		return ezcapsolver.CloudflareMainBody{}, err
	}
	_, tail, found := strings.Cut(history, "cf_chl_rt_tk=")
	if token, _, _ := strings.Cut(strings.SplitN(tail, "&", 2)[0], "#"); !found || token == "" {
		return ezcapsolver.CloudflareMainBody{}, pageError("the history path has no `cf_chl_rt_tk` token")
	}

	compact, err := options.compact()
	if err != nil {
		return ezcapsolver.CloudflareMainBody{}, pageError(
			fmt.Sprintf("`window._cf_chl_opt` cannot be re-encoded: %v", err))
	}
	cH, _ := requiredOption(options, "cH")
	cUPMDTk, _ := requiredOption(options, "cUPMDTk")
	return ezcapsolver.CloudflareMainBody{
		Payload:                   base64.StdEncoding.EncodeToString([]byte(compact)),
		URL:                       address,
		CH:                        cH,
		CUPMDTk:                   cUPMDTk,
		ConcatHistoryReplaceState: origin + history,
	}, nil
}

// requiredOption returns an option the page must carry as a non-empty string.
func requiredOption(options jsonValue, key string) (string, error) {
	value, present := options.field(key)
	if !present || value.kind != kindString || value.text == "" {
		return "", pageError(fmt.Sprintf("option `%s` is missing or is not a non-empty string", key))
	}
	return value.text, nil
}

// readAddress decodes the first string literal the pattern captures after the
// options object, which ends at from.
//
// The reference flow searches the whole script from that position, so a word
// boundary there sees the text before it. That text is always the `}` closing
// the object, which no word character is, so searching the rest of the script
// on its own finds the same match. The literal must be a path on the page's
// own origin; see isSitePath.
func readAddress(address *regexp.Regexp, script string, from int, what string) (string, error) {
	found := address.FindStringSubmatch(script[from:])
	if found == nil {
		return "", pageError(what + " not found")
	}
	decoded, err := DecodeString(found[1])
	if err != nil {
		return "", err
	}
	if decoded == "" {
		return "", pageError(what + " is empty")
	}
	if !isSitePath(decoded) {
		return "", pageError(what + " is not a path on the site")
	}
	return decoded, nil
}

// isSitePath reports whether a page literal is a path on the page's own
// origin.
//
// Both literals are appended to the origin as text, so they must start with a
// single `/`. Anything else moves the address off the site: `@host` turns the
// origin into userinfo, `.suffix` or `suffix` extends its host, and `:port`
// changes its port. A leading `//` or `/\` would name another host to any URL
// resolver, such as a browser's.
func isSitePath(address string) bool {
	return strings.HasPrefix(address, "/") &&
		!strings.HasPrefix(address, "//") && !strings.HasPrefix(address, `/\`)
}

// JSDParams are the parameters of a JSD or precursor page, from
// `window.__CF$cv$params`.
type JSDParams struct {
	// R is the `r` value, never empty.
	R string
	// T is the `t` value, empty when the page leaves it out.
	T string
	// API reports whether the object carries an `api` property.
	API bool
}

// ParseJSDParams reads the JSD parameters exactly as `scrawl_jsd_page` does: by
// fixed markers rather than a parser, so the same pages pass and fail.
func ParseJSDParams(page string) (JSDParams, error) {
	missing := pageError("JSD page: the `__CF$cv$params` assignment is missing")
	rMissing := pageError("JSD page: `r` is missing or empty")

	_, source, found := strings.Cut(page, jsdParamsStart)
	if !found {
		return JSDParams{}, missing
	}
	object, _, found := strings.Cut(source, "}")
	if !found {
		return JSDParams{}, missing
	}
	rest, isR := strings.CutPrefix(object, "r:'")
	r, _, closed := strings.Cut(rest, "'")
	if !isR || !closed || r == "" {
		return JSDParams{}, rMissing
	}
	params := JSDParams{R: r, API: strings.Contains(object, ",api:")}
	if _, source, hasT := strings.Cut(object, ",t:"); hasT {
		quoted, isQuoted := strings.CutPrefix(source, "'")
		t, _, closed := strings.Cut(quoted, "'")
		if !isQuoted || !closed {
			return JSDParams{}, pageError("JSD page: `t` must be a quoted string")
		}
		params.T = t
	}
	return params, nil
}

// ChallengeToken returns the `__cf_chl_tk=…` pair inside `cUPMDTk`, which the
// final challenge submission carries in its referer, as `send_hash` reads it.
func ChallengeToken(cUPMDTk string) (string, error) {
	token := challengeTokenPair.FindString(cUPMDTk)
	if token == "" {
		return "", pageError("`cUPMDTk` holds no challenge token")
	}
	if token == emptyChallengeToken {
		return "", pageError("the challenge token in `cUPMDTk` is empty")
	}
	return token, nil
}

// pageError is an error about a page the flow cannot read.
func pageError(detail string) error {
	return errors.New("challenge page: " + detail)
}
