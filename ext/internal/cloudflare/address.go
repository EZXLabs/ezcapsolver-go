package cloudflare

// Addresses a Cloudflare run requests or reports.
//
// A page address is normalized the way a browser's URL parser does it, so the
// address and its origin read as Cloudflare's own script sees them: the host
// lowercased and, when it is not ASCII, IDNA-encoded; a default port left out;
// `/` as the path of an address that has none.

import (
	"fmt"
	"math/rand/v2"
	"net"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// ChallengesOrigin is the origin standalone Turnstile pages are served from.
const ChallengesOrigin = "https://challenges.cloudflare.com"

const (
	// segmentAlphabet is what the random segment of a Turnstile page address is
	// drawn from.
	segmentAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	// segmentLength is the length of that segment.
	segmentLength = 5
)

// defaultPorts maps each scheme a page address may use to the port its origin
// leaves out.
var defaultPorts = map[string]string{"http": "80", "https": "443"}

// hostProfile maps a host to its ASCII form as browsers do (UTS 46, the URL
// Standard's settings): nontransitional, with Bidi and joiner checks, and
// without the STD3 and hyphen rules, so a host such as `my_host.example` stays
// valid.
var hostProfile = idna.New(
	idna.MapForLookup(),
	idna.BidiRule(),
	idna.Transitional(false),
	idna.StrictDomainName(false),
	idna.CheckHyphens(false),
	idna.CheckJoiners(true),
)

// SiteAddress is a page address on the protected site, checked once and read
// several ways.
type SiteAddress struct {
	page   *url.URL
	origin string
}

// ParseSiteAddress checks an http or https address, naming field in the error.
func ParseSiteAddress(raw, field string) (SiteAddress, error) {
	invalid := func(reason string) error {
		return fmt.Errorf("%s %q is not a valid http(s) URL: %s", field, raw, reason)
	}
	page, err := url.Parse(raw)
	if err != nil {
		return SiteAddress{}, invalid(err.Error())
	}
	page.Scheme = strings.ToLower(page.Scheme)
	defaultPort, known := defaultPorts[page.Scheme]
	if !known {
		return SiteAddress{}, invalid(fmt.Sprintf("unsupported scheme %q", page.Scheme))
	}
	if page.Opaque != "" || page.Host == "" {
		return SiteAddress{}, invalid("it has no host")
	}

	host, err := asciiHost(page.Hostname())
	if err != nil {
		return SiteAddress{}, invalid(err.Error())
	}
	port := page.Port()
	if port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return SiteAddress{}, invalid(fmt.Sprintf("invalid port %q", port))
		}
		port = strconv.FormatUint(number, 10)
	}
	if port == defaultPort {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	page.Host = host
	if page.Path == "" {
		page.Path, page.RawPath = "/", ""
	}
	return SiteAddress{page: page, origin: page.Scheme + "://" + host}, nil
}

// asciiHost is a host as browsers send it: an IP address as it is, a name
// lowercased and, when it is not ASCII, IDNA-encoded.
func asciiHost(host string) (string, error) {
	if host == "" {
		return "", fmt.Errorf("it has no host")
	}
	if net.ParseIP(host) != nil {
		return host, nil
	}
	if isASCII(host) {
		return strings.ToLower(host), nil
	}
	ascii, err := hostProfile.ToASCII(host)
	if err != nil {
		return "", fmt.Errorf("invalid host: %w", err)
	}
	return ascii, nil
}

// isASCII reports whether text is all ASCII.
func isASCII(text string) bool {
	for index := range len(text) {
		if text[index] >= 0x80 {
			return false
		}
	}
	return true
}

// WebsiteURL is the address as sent in websiteURL, with `/` as its path when it
// had none.
func (a SiteAddress) WebsiteURL() string { return a.page.String() }

// Origin is `scheme://host[:port]`, with the host in ASCII and a default port
// left out.
func (a SiteAddress) Origin() string { return a.origin }

// SubmitReferer is the referer of the final challenge submission: the page
// address without its fragment, with the challenge token appended as a query
// parameter.
//
// Like the reference flow, it joins with `&` whenever the address already holds
// a `=`, and with `?` otherwise.
func (a SiteAddress) SubmitReferer(challengeToken string) string {
	page := *a.page
	page.Fragment, page.RawFragment = "", ""
	referer := page.String()
	if strings.Contains(referer, "=") {
		return referer + "&" + challengeToken
	}
	return referer + "?" + challengeToken
}

// TurnstilePageURL is the address of a standalone Turnstile page for one
// widget.
func TurnstilePageURL(base, nowVersion, random, siteKey string) string {
	return base + "/cdn-cgi/challenge-platform/h/" + nowVersion + "/turnstile/f/av0/rch/" +
		random + "/" + siteKey + "/light/fbE/new/normal?lang=auto"
}

// RandomSegment returns five random characters from `[a-z0-9]`, the per-load
// segment of a Turnstile page address.
func RandomSegment() string {
	segment := make([]byte, segmentLength)
	for index := range segment {
		segment[index] = segmentAlphabet[rand.IntN(len(segmentAlphabet))]
	}
	return string(segment)
}
