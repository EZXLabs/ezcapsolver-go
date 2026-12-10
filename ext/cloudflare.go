package ext

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/EZXLabs/ezcapsolver-go"
	"github.com/EZXLabs/ezcapsolver-go/ext/internal/cloudflare"
)

// Errors of the Cloudflare workflows. An API call they make fails with the error
// the client returned, so the ezcapsolver sentinels still classify it: a step
// the service refuses comes back as an [*ezcapsolver.APIError] carrying the
// refusal's code.
var (
	// ErrCloudflare reports a run that cannot go on: an unusable website
	// address, a page or a step answer missing what the next step needs, a page
	// or script redirect pointing off the site, or a submission Cloudflare did
	// not accept.
	ErrCloudflare = errors.New("ext: cloudflare workflow failed")

	// ErrCloudflareBrowserRequest reports a request through the caller's
	// session that failed. The lkrequest error stays reachable through
	// errors.As.
	ErrCloudflareBrowserRequest = errors.New("ext: cloudflare browser request failed")
)

// CloudflareBrowser is a browser identity the service supports, as step 1
// returns it.
//
// The workflows send these headers on every request through your session, whose
// TLS fingerprint should be that of the same Chrome version. Send them when you
// fetch the page too.
type CloudflareBrowser struct {
	// UserAgent is the User-Agent header.
	UserAgent string
	// SecChUa is the Sec-CH-UA header.
	SecChUa string
	// SecChUaFullVersion is the Sec-CH-UA-Full-Version header.
	SecChUaFullVersion string
	// SecChUaFullVersionList is the Sec-CH-UA-Full-Version-List header.
	SecChUaFullVersionList string
	// AcceptLanguage is the Accept-Language header.
	AcceptLanguage string
	// SecChUaPlatformVersion is the Sec-CH-UA-Platform-Version header.
	SecChUaPlatformVersion string
}

// identity is the browser in the form the header sets take.
func (b CloudflareBrowser) identity() cloudflare.Identity {
	return cloudflare.Identity{
		UserAgent:              b.UserAgent,
		SecChUa:                b.SecChUa,
		SecChUaFullVersion:     b.SecChUaFullVersion,
		SecChUaFullVersionList: b.SecChUaFullVersionList,
		AcceptLanguage:         b.AcceptLanguage,
		SecChUaPlatformVersion: b.SecChUaPlatformVersion,
	}
}

// CloudflareClearance is what clearing a Cloudflare challenge leaves behind.
type CloudflareClearance struct {
	// Cookies are the cookies the session holds for the page, `cf_clearance`
	// among them; the session keeps them too. When a name appears more than
	// once, the first one is kept.
	Cookies map[string]string
	// Body is the body of the response to the final submission of a challenge
	// page. It is empty for a JSD challenge, and when that submission answered
	// with a redirect.
	Body string
	// Browser is the browser the run presented itself as. The cookies are tied
	// to it: send these headers, with a matching TLS fingerprint and from the
	// same IP, on every request that carries them.
	Browser CloudflareBrowser
}

// CloudflareTurnstileToken is a Turnstile token, and the browser it was
// produced for.
type CloudflareTurnstileToken struct {
	// Token is the value to submit with the protected form.
	Token string
	// Browser is the browser the run presented itself as; submit the token with
	// these headers.
	Browser CloudflareBrowser
}

// Cloudflare runs the Cloudflare workflows through one client, and keeps what
// steps 1 and 10 named for the runs after it.
//
// Every step is billed, and both answers hold until the service retires them,
// so build one Cloudflare per client and share it: it is safe for concurrent
// use, and runs that need step 1 or 10 at the same moment pay for one call.
type Cloudflare struct {
	client *ezcapsolver.EzCapSolverClient
	// browser is the browser step 1 named.
	browser *kept[CloudflareBrowser]
	// turnstileVersion is the Turnstile version (`now_version`) step 10 named.
	turnstileVersion *kept[string]
	// challengesOrigin is where standalone Turnstile pages are loaded from;
	// tests point it at a local server.
	challengesOrigin string
}

// NewCloudflare returns the Cloudflare workflows of client.
func NewCloudflare(client *ezcapsolver.EzCapSolverClient) *Cloudflare {
	return &Cloudflare{
		client:           client,
		browser:          newKept[CloudflareBrowser](),
		turnstileVersion: newKept[string](),
		challengesOrigin: cloudflare.ChallengesOrigin,
	}
}

// Browser returns the browser the Cloudflare workflows present, asking step 1
// the first time.
//
// Step 1 runs once per Cloudflare value; later calls return the same browser
// until a workflow reports it retired. Fetch the page with these headers,
// through a session whose TLS fingerprint is that of the same Chrome version.
//
// It fails with [ErrCloudflare] when step 1 answers without a field of the
// browser, which is then not kept, so the next call asks again. An API call
// fails as from [ezcapsolver.EzCapSolverClient.SyncSolveCloudFlareTaskProxyless].
func (c *Cloudflare) Browser(ctx context.Context) (CloudflareBrowser, error) {
	if err := c.check(); err != nil {
		return CloudflareBrowser{}, err
	}
	browser, err := c.keptBrowser(ctx)
	if err != nil {
		return CloudflareBrowser{}, err
	}
	return *browser, nil
}

// check fails a Cloudflare value that NewCloudflare did not build.
func (c *Cloudflare) check() error {
	if c == nil || c.client == nil || c.browser == nil {
		return fmt.Errorf("%w: build the workflows with NewCloudflare and a client", ErrCloudflare)
	}
	return nil
}

// logger is the client's logger, which the workflows log through.
func (c *Cloudflare) logger() *slog.Logger { return c.client.Logger() }
