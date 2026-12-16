package ext

// The Cloudflare workflows.
//
// Every step is a CloudFlareTaskProxyless task on the synchronous endpoint;
// between steps the caller's session fetches what the last one named. The
// order and the parameters follow the reference flow (CloudFlare.py).

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/EZXLabs/ezcapsolver-go"
	"github.com/EZXLabs/ezcapsolver-go/ext/internal/cloudflare"
	"github.com/EZXLabs/lkrequest-go/lkrequest"
)

const (
	// clickThreshold is the length, in characters, from which a big-array reply
	// needs the click step.
	clickThreshold = 12_000
	// clickDelay is the pause before the click step, as the reference flow
	// takes.
	clickDelay = time.Second
	// stillChallenged is the text of a challenge page, still there when a
	// submission was not accepted.
	stillChallenged = "Just a moment..."
	// uaNotSupported is the error code of a step refusing the browser of step
	// 1, which the service has retired.
	uaNotSupported = "Cloudflare_UA_NOT_SUPPORTED"
	// turnstileVersionNotSupported is the error code of a step refusing the
	// Turnstile version of step 10, which the service has retired.
	turnstileVersionNotSupported = "Cloudflare_TURNSTILE_VERSION_NOT_SUPPORTED"
)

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
// then submits the final form back to the page; a JSD or precursor challenge
// loads its script, runs step 11 and posts what it returns. Every request goes
// through session, which stays open, so the cookies Cloudflare issues land in
// it: keep using it for the site.
//
// Every step is a CloudFlareTaskProxyless task on the synchronous endpoint, so
// a run costs 7 or 8 tasks for a challenge page (step 7 runs only when
// Cloudflare asks for a click), or 1 for a JSD challenge. A step answering
// Cloudflare_UA_NOT_SUPPORTED means the service has retired the browser: the
// error is returned, and the next [Cloudflare.Browser] asks step 1 for a new
// one. Build a session for it, fetch the page again and call this again.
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
	site, err := cloudflare.ParseSiteAddress(websiteURL, "websiteURL")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCloudflare, err)
	}
	kind := cloudflare.Classify(html)
	if kind == cloudflare.Plain {
		c.logger().InfoContext(ctx, "cloudflare did not challenge the page")
		return nil, nil
	}
	browser, err := c.keptBrowser(ctx)
	if err != nil {
		return nil, err
	}
	run := c.newRun(session, browser, site)
	var clearance CloudflareClearance
	if kind == cloudflare.Challenge {
		clearance, err = run.challengePage(ctx, html)
	} else {
		clearance, err = run.jsd(ctx, html, kind == cloudflare.Precursor)
	}
	if err != nil {
		c.forgetRetiredBrowser(ctx, browser, err)
		return nil, err
	}
	c.logger().InfoContext(ctx, "cloudflare challenge passed", "cookies", len(clearance.Cookies))
	return &clearance, nil
}

// SolveTurnstileChallenge gets the token of a standalone Cloudflare Turnstile
// widget, through your session.
//
// Build session as for [Cloudflare.SolveChallenge]. Step 10 names the Turnstile
// version the widget's page address is built from, and steps 4 to 8 work
// through the widget, loading and posting what each one names through session.
// Step 8 returns the token. Pass an empty action or cdata when the widget sets
// none.
//
// Every step is a CloudFlareTaskProxyless task on the synchronous endpoint, so
// a run costs 4 tasks, or 5 when Cloudflare asks for a click. Steps 1 and 10 are
// asked once per Cloudflare value and their answers kept for later runs. A step
// answering Cloudflare_TURNSTILE_VERSION_NOT_SUPPORTED means the service has
// retired that version: step 10 is asked again and steps 4 to 8 run once more on
// the new one. When that one is refused too, the error is returned and the next
// run asks step 10 first. A step answering Cloudflare_UA_NOT_SUPPORTED is
// returned as it is with [Cloudflare.SolveChallenge], and the next
// [Cloudflare.Browser] asks step 1 for a new browser.
//
// Submit the token with the headers of [CloudflareTurnstileToken.Browser].
//
// Errors match [ErrCloudflare] when the run cannot go on: an unusable
// websiteURL, or a step answer missing what the next step needs; and
// [ErrCloudflareBrowserRequest] when a request through session fails. An API
// call fails with the error the client returned, as from
// [ezcapsolver.EzCapSolverClient.SyncSolveCloudFlareTaskProxyless]. Canceling
// ctx ends the run.
func (c *Cloudflare) SolveTurnstileChallenge(
	ctx context.Context, session *lkrequest.Session, websiteURL, websiteKey, action, cdata string,
) (*CloudflareTurnstileToken, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	if session == nil {
		return nil, fmt.Errorf("%w: a session is required", ErrCloudflare)
	}
	site, err := cloudflare.ParseSiteAddress(websiteURL, "websiteURL")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCloudflare, err)
	}
	browser, err := c.keptBrowser(ctx)
	if err != nil {
		return nil, err
	}
	run := c.newRun(session, browser, site)
	token, err := run.turnstileToken(ctx, widget{websiteKey: websiteKey, action: action, cdata: cdata})
	if err != nil {
		c.forgetRetiredBrowser(ctx, browser, err)
		return nil, err
	}
	c.logger().InfoContext(ctx, "cloudflare turnstile token issued")
	return &CloudflareTurnstileToken{Token: token, Browser: *browser}, nil
}

// keptBrowser is the browser to present: the one an earlier step 1 of this
// Cloudflare value named, or, the first time, a new one.
func (c *Cloudflare) keptBrowser(ctx context.Context) (*CloudflareBrowser, error) {
	return c.browser.get(ctx, c.fetchBrowser)
}

// fetchBrowser is step 1: the browser identity the service supports.
func (c *Cloudflare) fetchBrowser(ctx context.Context) (CloudflareBrowser, error) {
	answer, err := c.step(ctx, &ezcapsolver.CloudflareTask{Step: ezcapsolver.CloudflareStepUAVersion})
	if err != nil {
		return CloudflareBrowser{}, err
	}
	browser := CloudflareBrowser{
		UserAgent:              answer.UserAgent,
		SecChUa:                answer.SecChUa,
		SecChUaFullVersion:     answer.SecChUaFullVersion,
		SecChUaFullVersionList: answer.SecChUaFullVersionList,
		AcceptLanguage:         answer.AcceptLanguage,
		SecChUaPlatformVersion: answer.SecChUaPlatformVersion,
	}
	for _, field := range []struct{ name, value string }{
		{"user_agent", browser.UserAgent},
		{"sec_ch_ua", browser.SecChUa},
		{"sec_ch_ua_full_version", browser.SecChUaFullVersion},
		{"sec_ch_ua_full_version_list", browser.SecChUaFullVersionList},
		{"accept_language", browser.AcceptLanguage},
		{"sec_ch_ua_platform_version", browser.SecChUaPlatformVersion},
	} {
		if field.value == "" {
			return CloudflareBrowser{}, missing(1, field.name)
		}
	}
	c.logger().InfoContext(ctx, "cloudflare step 1 named the browser to present; later runs reuse it",
		"user_agent", browser.UserAgent)
	return browser, nil
}

// keptTurnstileVersion is the Turnstile version standalone widgets load: the
// one an earlier step 10 of this Cloudflare value named, or, the first time, a
// new one.
func (c *Cloudflare) keptTurnstileVersion(ctx context.Context) (*string, error) {
	return c.turnstileVersion.get(ctx, c.fetchTurnstileVersion)
}

// fetchTurnstileVersion is step 10: the Turnstile version the service supports.
func (c *Cloudflare) fetchTurnstileVersion(ctx context.Context) (string, error) {
	answer, err := c.step(ctx, &ezcapsolver.CloudflareTask{Step: ezcapsolver.CloudflareStepTurnstileVersion})
	if err != nil {
		return "", err
	}
	if answer.NowVersion == "" {
		return "", missing(10, "now_version")
	}
	c.logger().InfoContext(ctx, "cloudflare step 10 named the Turnstile version; later runs reuse it",
		"now_version", answer.NowVersion)
	return answer.NowVersion, nil
}

// step runs one CloudFlareTaskProxyless step and returns its answer.
//
// A failure is logged with the step's number, which the error does not carry,
// and returned.
func (c *Cloudflare) step(ctx context.Context, task *ezcapsolver.CloudflareTask) (ezcapsolver.CloudflareSolution, error) {
	number := int(task.Step)
	c.logger().DebugContext(ctx, "running a cloudflare step", "step", number)
	solved, err := c.client.SyncSolveCloudFlareTaskProxyless(ctx, task)
	if err != nil {
		c.logger().WarnContext(ctx, "cloudflare step failed", "step", number, "error", err)
		return ezcapsolver.CloudflareSolution{}, err
	}
	return solved.Solution, nil
}

// forgetRetiredBrowser drops browser when err reports the service retired it.
//
// The session belongs to the caller, so only the caller can start over with a
// new browser; the next Browser call asks step 1 for one.
func (c *Cloudflare) forgetRetiredBrowser(ctx context.Context, browser *CloudflareBrowser, err error) {
	if !hasErrorCode(err, uaNotSupported) {
		return
	}
	c.browser.discard(ctx, browser)
	c.logger().WarnContext(ctx,
		"the service no longer supports the cloudflare browser; the next Browser call asks step 1 for a new one",
		"user_agent", browser.UserAgent)
}

// widget is a standalone Turnstile widget, as the caller names it.
type widget struct {
	websiteKey, action, cdata string
}

// cloudflareRun is one run: the workflows, the caller's session, the browser it
// presents and the page address.
type cloudflareRun struct {
	*Cloudflare
	session *lkrequest.Session
	// presented is the browser the run presents, as kept by the Cloudflare
	// value; identity is the same browser in the form the header sets take.
	presented *CloudflareBrowser
	identity  cloudflare.Identity
	site      cloudflare.SiteAddress
}

// newRun prepares a run through session, presenting browser.
func (c *Cloudflare) newRun(
	session *lkrequest.Session, browser *CloudflareBrowser, site cloudflare.SiteAddress,
) *cloudflareRun {
	return &cloudflareRun{
		Cloudflare: c, session: session, presented: browser, identity: browser.identity(), site: site,
	}
}

// get sends a GET through the session. The status is not checked.
func (r *cloudflareRun) get(ctx context.Context, address string, headers []cloudflare.Header) (cloudflare.Reply, error) {
	reply, err := cloudflare.Get(ctx, r.session, address, headers)
	if err != nil {
		return cloudflare.Reply{}, fmt.Errorf("%w: %w", ErrCloudflareBrowserRequest, err)
	}
	return reply, nil
}

// post sends a POST with a text body through the session. The status is not
// checked.
func (r *cloudflareRun) post(
	ctx context.Context, address string, headers []cloudflare.Header, body string,
) (cloudflare.Reply, error) {
	reply, err := cloudflare.Post(ctx, r.session, address, headers, body)
	if err != nil {
		return cloudflare.Reply{}, fmt.Errorf("%w: %w", ErrCloudflareBrowserRequest, err)
	}
	return reply, nil
}

// cookies is what the session holds for the page.
func (r *cloudflareRun) cookies() (map[string]string, error) {
	cookies, err := cloudflare.Cookies(r.session, r.site.WebsiteURL())
	if err != nil {
		return nil, fmt.Errorf("%w: reading the session's cookies: %w", ErrCloudflare, err)
	}
	return cookies, nil
}

// challengePage clears a challenge page: steps 2 and 3, the Turnstile the page
// embeds, then step 9 and the final submission (`solve_normal_challenge`).
func (r *cloudflareRun) challengePage(ctx context.Context, page string) (CloudflareClearance, error) {
	origin, websiteURL := r.site.Origin(), r.site.WebsiteURL()
	mainBody, err := cloudflare.ParseChallengePage(page, origin)
	if err != nil {
		return CloudflareClearance{}, fmt.Errorf("%w: %w", ErrCloudflare, err)
	}
	// Read up front: without it the final submission cannot be made, and
	// finding that out after step 9 would waste every step before it.
	token, err := cloudflare.ChallengeToken(mainBody.CUPMDTk)
	if err != nil {
		return CloudflareClearance{}, fmt.Errorf("%w: %w", ErrCloudflare, err)
	}
	submitReferer := r.site.SubmitReferer(token)

	script, err := r.get(ctx, origin+mainBody.URL, r.identity.ChallengeScript(mainBody.ConcatHistoryReplaceState))
	if err != nil {
		return CloudflareClearance{}, err
	}
	firstScript, err := r.step(ctx, &ezcapsolver.CloudflareTask{
		Step:               ezcapsolver.CloudflareStepFirstScript,
		SecChUaFullVersion: r.presented.SecChUaFullVersion,
		WebsiteURL:         websiteURL,
		FirstScriptText:    encodeBase64(script.Text()),
		MainBody:           &mainBody,
	})
	if err != nil {
		return CloudflareClearance{}, err
	}
	if missingJSON(firstScript.Payload) {
		return CloudflareClearance{}, missing(2, "payload")
	}
	if firstScript.FirstFlowURL == "" {
		return CloudflareClearance{}, missing(2, "first_flow_url")
	}
	if firstScript.EncodePayload == "" {
		return CloudflareClearance{}, missing(2, "encodePayload")
	}
	scriptPayload, firstFlowURL := firstScript.Payload, firstScript.FirstFlowURL

	firstFlow, err := r.post(ctx, firstFlowURL,
		r.identity.ChallengeFlow(firstScript.EncodePayload, mainBody.CH, origin, websiteURL),
		firstScript.EncodePayload)
	if err != nil {
		return CloudflareClearance{}, err
	}
	firstFlowData, err := r.step(ctx, &ezcapsolver.CloudflareTask{
		Step:                 ezcapsolver.CloudflareStepFirstFlow,
		FirstFlow5s:          firstFlow.Text(),
		WebsiteURL:           websiteURL,
		Script5sPayload:      scriptPayload,
		Script5sFirstFlowURL: firstFlowURL,
		MainBody:             &mainBody,
	})
	if err != nil {
		return CloudflareClearance{}, err
	}
	if missingJSON(firstFlowData.Payload) {
		return CloudflareClearance{}, missing(3, "payload")
	}
	if firstFlowData.TurnPageURL == "" {
		return CloudflareClearance{}, missing(3, "turnPageUrl")
	}

	smallArray, err := r.turnstileCore(ctx, turnstileRun{
		pageURL: firstFlowData.TurnPageURL,
		challenge: &challengeState{
			mainBody:         &mainBody,
			firstFlowPayload: firstFlowData.Payload,
			scriptPayload:    scriptPayload,
		},
	})
	if err != nil {
		return CloudflareClearance{}, err
	}

	smallArrayReply, err := r.post(ctx, firstFlowURL,
		r.identity.ChallengeFlow(smallArray, mainBody.CH, origin, websiteURL), smallArray)
	if err != nil {
		return CloudflareClearance{}, err
	}
	final, err := r.step(ctx, &ezcapsolver.CloudflareTask{
		Step:               ezcapsolver.CloudflareStepFinalSubmit,
		SmallArrayResponse: smallArrayReply.Text(),
		Script5sPayload:    scriptPayload,
		MainBody:           &mainBody,
	})
	if err != nil {
		return CloudflareClearance{}, err
	}
	if final.EncodePayload == "" {
		return CloudflareClearance{}, missing(9, "encodePayload")
	}

	verdict, err := r.post(ctx, websiteURL,
		r.identity.ChallengeSubmit(final.EncodePayload, origin, submitReferer), final.EncodePayload)
	if err != nil {
		return CloudflareClearance{}, err
	}
	body := verdict.Text()
	if verdict.Status == 403 && strings.Contains(body, stillChallenged) {
		return CloudflareClearance{}, fmt.Errorf(
			"%w: the 5-second challenge was not cleared: the submission came back as the challenge page",
			ErrCloudflare)
	}
	if verdict.Status == 302 {
		// A redirect carries no page; the caller follows it with the cookies.
		body = ""
	}
	cookies, err := r.cookies()
	if err != nil {
		return CloudflareClearance{}, err
	}
	return CloudflareClearance{Cookies: cookies, Body: body, Browser: *r.presented}, nil
}

// jsd clears a JSD or precursor challenge: its script, which redirects once
// within the site's origin, step 11, and the submission it returns
// (`solve_jsd`, `scrawl_jsd_page`).
func (r *cloudflareRun) jsd(ctx context.Context, page string, isPrecursor bool) (CloudflareClearance, error) {
	origin := r.site.Origin()
	params, err := cloudflare.ParseJSDParams(page)
	if err != nil {
		return CloudflareClearance{}, fmt.Errorf("%w: %w", ErrCloudflare, err)
	}
	kind := "jsd"
	if isPrecursor {
		kind = "precursor"
	}

	mainJS, err := url.Parse(origin + "/cdn-cgi/challenge-platform/scripts/" + kind + "/main.js")
	if err != nil {
		return CloudflareClearance{}, fmt.Errorf("%w: the %s script address: %w", ErrCloudflare, kind, err)
	}
	mainJS.RawQuery = url.Values{"ray": {params.R}}.Encode()
	redirect, err := r.get(ctx, mainJS.String(), r.identity.JSDScript())
	if err != nil {
		return CloudflareClearance{}, err
	}
	if redirect.Status != 302 {
		return CloudflareClearance{}, fmt.Errorf("%w: the %s script answered %d instead of a redirect",
			ErrCloudflare, kind, redirect.Status)
	}
	location, sent := redirect.Header("location")
	if !sent {
		return CloudflareClearance{}, fmt.Errorf("%w: the %s script redirect has no location", ErrCloudflare, kind)
	}
	target, err := url.Parse(location)
	if err != nil {
		return CloudflareClearance{}, fmt.Errorf("%w: the %s script redirect %q: %w",
			ErrCloudflare, kind, location, err)
	}
	scriptURL := mainJS.ResolveReference(target).String()
	// Follow only a redirect that stays on the site's origin: one anywhere else
	// could aim the session at any host, internal ones included, and hand what
	// answers to step 11. Comparing the text that is sent needs no second URL
	// parser to agree with lkrequest's: every parser ends the authority at the
	// slash after the origin.
	if !strings.HasPrefix(scriptURL, origin+"/") {
		return CloudflareClearance{}, fmt.Errorf("%w: the %s script redirects off the site's origin",
			ErrCloudflare, kind)
	}
	script, err := r.get(ctx, scriptURL, r.identity.JSDScript())
	if err != nil {
		return CloudflareClearance{}, err
	}

	answer, err := r.step(ctx, &ezcapsolver.CloudflareTask{
		Step:               ezcapsolver.CloudflareStepJSD,
		SecChUaFullVersion: r.presented.SecChUaFullVersion,
		JsdPage: &ezcapsolver.CloudflareJsdPage{
			ParamsR:    params.R,
			ParamsT:    params.T,
			ParamsAPI:  params.API,
			ScriptText: encodeBase64(script.Text()),
		},
		WebsiteURL:  r.site.WebsiteURL(),
		IsPrecursor: ezcapsolver.Ptr(isPrecursor),
	})
	if err != nil {
		return CloudflareClearance{}, err
	}
	if answer.FinallyURL == "" {
		return CloudflareClearance{}, missing(11, "finally_url")
	}
	if answer.EncodePayload == "" {
		return CloudflareClearance{}, missing(11, "encodePayload")
	}

	verdict, err := r.post(ctx, answer.FinallyURL, r.identity.JSDSubmit(origin), answer.EncodePayload)
	if err != nil {
		return CloudflareClearance{}, err
	}
	if verdict.Status != 200 {
		return CloudflareClearance{}, fmt.Errorf("%w: the %s submission was rejected with status %d",
			ErrCloudflare, kind, verdict.Status)
	}
	cookies, err := r.cookies()
	if err != nil {
		return CloudflareClearance{}, err
	}
	return CloudflareClearance{Cookies: cookies, Browser: *r.presented}, nil
}

// turnstileToken works through a standalone widget at the kept Turnstile
// version and returns its token.
//
// When a step reports that version retired, step 10 is asked again and steps 4
// to 8 run once more on the new one, in the same session. A new version refused
// as well is dropped too, so the next run asks step 10 first.
func (r *cloudflareRun) turnstileToken(ctx context.Context, w widget) (string, error) {
	version, err := r.keptTurnstileVersion(ctx)
	if err != nil {
		return "", err
	}
	token, err := r.standaloneTurnstile(ctx, w, *version)
	if !hasErrorCode(err, turnstileVersionNotSupported) {
		return token, err
	}
	r.turnstileVersion.discard(ctx, version)
	r.logger().WarnContext(ctx,
		"the service no longer supports the kept Turnstile version; asking step 10 again and retrying the widget once",
		"now_version", *version)

	version, err = r.keptTurnstileVersion(ctx)
	if err != nil {
		return "", err
	}
	token, err = r.standaloneTurnstile(ctx, w, *version)
	if hasErrorCode(err, turnstileVersionNotSupported) {
		r.turnstileVersion.discard(ctx, version)
		r.logger().WarnContext(ctx,
			"the service no longer supports the Turnstile version either; the next run asks step 10 again",
			"now_version", *version)
	}
	return token, err
}

// standaloneTurnstile runs steps 4 to 8 on a standalone widget whose page is at
// Turnstile version nowVersion, and returns the token.
func (r *cloudflareRun) standaloneTurnstile(ctx context.Context, w widget, nowVersion string) (string, error) {
	pageURL := cloudflare.TurnstilePageURL(r.challengesOrigin, nowVersion, cloudflare.RandomSegment(), w.websiteKey)
	return r.turnstileCore(ctx, turnstileRun{pageURL: pageURL, standalone: &w})
}

// turnstileRun is one run of the Turnstile steps 4 to 8: the page to load, and
// the flow it belongs to, exactly one of challenge and standalone.
type turnstileRun struct {
	pageURL string
	// challenge is the state of the challenge page that embeds the Turnstile.
	challenge *challengeState
	// standalone is the widget a standalone Turnstile challenge solves.
	standalone *widget
}

// challengeState is what the challenge page flow carries into its Turnstile.
type challengeState struct {
	mainBody *ezcapsolver.CloudflareMainBody
	// firstFlowPayload is the payload of step 3.
	firstFlowPayload json.RawMessage
	// scriptPayload is the payload of step 2.
	scriptPayload json.RawMessage
}

// turnstileCore runs steps 4 to 8 on one Turnstile, shared by the challenge and
// the Turnstile challenge flows. It returns the encodePayload of step 8: the
// small-array payload of a challenge page, or the token of a standalone widget.
func (r *cloudflareRun) turnstileCore(ctx context.Context, run turnstileRun) (string, error) {
	websiteURL := r.site.WebsiteURL()
	page, err := r.get(ctx, run.pageURL, r.identity.TurnstilePage(websiteURL))
	if err != nil {
		return "", err
	}
	scriptTask := &ezcapsolver.CloudflareTask{
		Step:                       ezcapsolver.CloudflareStepTurnstileScript,
		TurnstilePage:              encodeBase64(page.Text()),
		WebsiteURL:                 websiteURL,
		FirstFlowData5sTurnPageURL: run.pageURL,
	}
	if run.challenge != nil {
		scriptTask.FirstFlowData5sPayload = run.challenge.firstFlowPayload
		scriptTask.MainBody = run.challenge.mainBody
	} else {
		// A standalone widget sends both, even empty.
		scriptTask.Action = ezcapsolver.Ptr(run.standalone.action)
		scriptTask.Cdata = ezcapsolver.Ptr(run.standalone.cdata)
	}
	scriptAnswer, err := r.step(ctx, scriptTask)
	if err != nil {
		return "", err
	}
	script, complete := scriptAnswer.TurnstileScript()
	if !complete {
		return "", fmt.Errorf("%w: step 4 returned an incomplete Turnstile script", ErrCloudflare)
	}

	firstFlow, err := r.post(ctx, script.SecondFlowURL,
		r.identity.TurnstileFlow(script.EncodePayload, script.TurnstileCH, run.pageURL, true),
		script.EncodePayload)
	if err != nil {
		return "", err
	}
	probes, err := r.step(ctx, &ezcapsolver.CloudflareTask{
		Step:                       ezcapsolver.CloudflareStepTurnstileFirstFlow,
		WebsiteURL:                 websiteURL,
		TurnstileFirstFlow:         firstFlow.Text(),
		FirstFlowData5sTurnPageURL: run.pageURL,
		TurnstileScript:            &script,
	})
	if err != nil {
		return "", err
	}
	for _, field := range []struct {
		name    string
		missing bool
	}{
		{"payload", missingJSON(probes.Payload)},
		{"status_url", probes.StatusURL == ""},
		{"png_url", probes.PngURL == ""},
		{"token_url", probes.TokenURL == ""},
	} {
		if field.missing {
			return "", missing(5, field.name)
		}
	}

	status, err := r.probeStatus(ctx, probes.StatusURL)
	if err != nil {
		return "", err
	}
	png, err := r.probeImage(ctx, probes.PngURL, run.pageURL)
	if err != nil {
		return "", err
	}
	okToken := r.probeToken(ctx, probes.TokenURL)
	bigArray, err := r.step(ctx, &ezcapsolver.CloudflareTask{
		Step:                          ezcapsolver.CloudflareStepBigArrayPayload,
		TurnstileFirstFlowDataPayload: probes.Payload,
		PngBase64:                     png,
		OkToken:                       ezcapsolver.Ptr(okToken),
		Status:                        status,
		TurnstileScriptPayload:        script.Payload,
	})
	if err != nil {
		return "", err
	}
	if missingJSON(bigArray.Payload) {
		return "", missing(6, "payload")
	}
	if bigArray.EncodePayload == "" {
		return "", missing(6, "encodePayload")
	}

	reply, err := r.post(ctx, script.SecondFlowURL,
		r.identity.TurnstileFlow(bigArray.EncodePayload, script.TurnstileCH, run.pageURL, false),
		bigArray.EncodePayload)
	if err != nil {
		return "", err
	}
	lastReply := reply.Text()
	clicked := utf8.RuneCountInString(lastReply) >= clickThreshold
	if clicked {
		r.logger().DebugContext(ctx, "the big-array reply asks for a click")
		if err := sleepFor(ctx, clickDelay); err != nil {
			return "", err
		}
		click, err := r.step(ctx, &ezcapsolver.CloudflareTask{
			Step:                       ezcapsolver.CloudflareStepClickPayload,
			BigArrayResponse:           lastReply,
			BigArrayPayload:            bigArray.Payload,
			FirstFlowData5sTurnPageURL: run.pageURL,
			TurnstileScript:            &script,
		})
		if err != nil {
			return "", err
		}
		if click.EncodePayload == "" {
			return "", missing(7, "encodePayload")
		}
		clickReply, err := r.post(ctx, script.SecondFlowURL,
			r.identity.TurnstileFlow(click.EncodePayload, script.TurnstileCH, run.pageURL, true),
			click.EncodePayload)
		if err != nil {
			return "", err
		}
		lastReply = clickReply.Text()
	}

	smallFlowTask := &ezcapsolver.CloudflareTask{
		Step:                   ezcapsolver.CloudflareStepSmallFlow,
		SmallFlow:              lastReply,
		IsClick:                ezcapsolver.Ptr(clicked),
		TurnstileScriptPayload: script.Payload,
		BigArrayPayload:        bigArray.Payload,
	}
	if run.challenge != nil {
		smallFlowTask.FirstFlowData5sPayload = run.challenge.firstFlowPayload
		smallFlowTask.Script5sPayload = run.challenge.scriptPayload
		// Only a challenge page waits; a standalone widget goes straight on.
		if err := sleepFor(ctx, smallFlowDelay); err != nil {
			return "", err
		}
	}
	smallFlow, err := r.step(ctx, smallFlowTask)
	if err != nil {
		return "", err
	}
	if smallFlow.EncodePayload == "" {
		return "", missing(8, "encodePayload")
	}
	return smallFlow.EncodePayload, nil
}

// smallFlowDelay is the pause a challenge page takes before step 8; a standalone
// Turnstile does not wait. It is a variable only so that tests can change it.
var smallFlowDelay = 2500 * time.Millisecond

// probeStatus is `status_<code>` of the status probe, retrying a failed request
// once (`get_status`).
func (r *cloudflareRun) probeStatus(ctx context.Context, address string) (string, error) {
	reply, err := r.get(ctx, address, r.identity.StatusProbe())
	if err != nil {
		if reply, err = r.get(ctx, address, r.identity.StatusProbe()); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("status_%d", reply.Status), nil
}

// probeImage is the probe image as base64, retrying a failed request once
// (`get_png`). An empty body, or one that is not a PNG, ends the run.
func (r *cloudflareRun) probeImage(ctx context.Context, address, referer string) (string, error) {
	reply, err := r.get(ctx, address, r.identity.ImageProbe(referer))
	if err != nil {
		if reply, err = r.get(ctx, address, r.identity.ImageProbe(referer)); err != nil {
			return "", err
		}
	}
	if len(reply.Body) == 0 {
		return "", fmt.Errorf("%w: the probe image is empty", ErrCloudflare)
	}
	contentType, _ := reply.Header("content-type")
	mediaType, _, _ := strings.Cut(contentType, ";")
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if mediaType != "image/png" {
		return "", fmt.Errorf("%w: the probe image is %q, not a PNG", ErrCloudflare, mediaType)
	}
	return base64.StdEncoding.EncodeToString(reply.Body), nil
}

// probeToken is the `cf-chl-peek` header of the token probe, or an empty
// string when the request fails or the header is missing (`get_ok_token`).
func (r *cloudflareRun) probeToken(ctx context.Context, address string) string {
	reply, err := r.get(ctx, address, r.identity.TokenProbe())
	if err != nil {
		r.logger().DebugContext(ctx, "the token probe failed; going on without its token", "error", err)
		return ""
	}
	token, _ := reply.Header("cf-chl-peek")
	return strings.TrimSpace(token)
}

// encodeBase64 is text as base64, the way pages and scripts travel to the
// service.
func encodeBase64(text string) string {
	return base64.StdEncoding.EncodeToString([]byte(text))
}

// missing is the error for a field the next step needs that a step left out.
func missing(step int, field string) error {
	return fmt.Errorf("%w: step %d returned no `%s`", ErrCloudflare, step, field)
}

// missingJSON reports whether an opaque payload is absent or null.
func missingJSON(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

// hasErrorCode reports whether err is the service refusing a step with code.
func hasErrorCode(err error, code string) bool {
	var refusal *ezcapsolver.APIError
	return errors.As(err, &refusal) && refusal.ErrorCode == code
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
