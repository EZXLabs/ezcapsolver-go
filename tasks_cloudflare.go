package ezcapsolver

import (
	"encoding/json"
	"fmt"
	"maps"
)

// Cloudflare5sTask clears a Cloudflare five-second interstitial.
type Cloudflare5sTask struct {
	// WebsiteURL is the URL protected by the challenge. Required.
	WebsiteURL string `json:"websiteURL"`
	// Proxy is the worker proxy. Required for this type, unlike most others.
	//
	// Format is `protocol://username:password@host:port` with protocol one of
	// http, https or socks5. Both credentials are required — the service rejects
	// an unauthenticated proxy — and the host may not be a private address.
	Proxy string `json:"proxy"`
	// RqData is optional challenge request data.
	//
	// Send it as an object. The service stringifies it itself when forwarding
	// to the worker, so pre-encoding it to a string produces double encoding.
	RqData map[string]any `json:"rqData,omitzero"`
	// Extra carries parameters this release does not model.
	Extra map[string]any `json:"-"`
}

func (t Cloudflare5sTask) MarshalJSON() ([]byte, error) {
	type wire Cloudflare5sTask
	return marshalWithExtra(wire(t), t.Extra)
}

// String renders the task with the proxy replaced, so %v and %+v keep its
// credentials out of logs.
func (t Cloudflare5sTask) String() string {
	type plain Cloudflare5sTask // drops String, so printing it cannot recurse
	t.Proxy = redactedOrEmpty(t.Proxy)
	return fmt.Sprintf("Cloudflare5sTask%+v", plain(t))
}

// GoString covers the %#v verb, which ignores Stringer.
func (t Cloudflare5sTask) GoString() string { return t.String() }

// CloudflareTurnstileTask requests a Cloudflare Turnstile token.
type CloudflareTurnstileTask struct {
	// WebsiteURL is the URL of the page containing the widget. Required.
	WebsiteURL string `json:"websiteURL"`
	// WebsiteKey is the Turnstile site key. Required.
	WebsiteKey string `json:"websiteKey"`
	// Proxy is the optional worker proxy.
	Proxy string `json:"proxy,omitzero"`
	// RqData is optional Turnstile metadata, sent as an object for the same
	// reason as [Cloudflare5sTask.RqData].
	RqData map[string]any `json:"rqData,omitzero"`
	// Extra carries parameters this release does not model.
	Extra map[string]any `json:"-"`
}

func (t CloudflareTurnstileTask) MarshalJSON() ([]byte, error) {
	type wire CloudflareTurnstileTask
	return marshalWithExtra(wire(t), t.Extra)
}

// String renders the task with the proxy replaced, so %v and %+v keep its
// credentials out of logs.
func (t CloudflareTurnstileTask) String() string {
	type plain CloudflareTurnstileTask // drops String, so printing it cannot recurse
	t.Proxy = redactedOrEmpty(t.Proxy)
	return fmt.Sprintf("CloudflareTurnstileTask%+v", plain(t))
}

// GoString covers the %#v verb, which ignores Stringer.
func (t CloudflareTurnstileTask) GoString() string { return t.String() }

// CloudflareStep selects which step of a [CloudflareTask] to run.
//
// Steps travel on the wire as JSON integers, 1 to 11. The type is an int rather
// than a closed set, so a step the service adds after this release can be sent
// as CloudflareStep(12) without waiting for an SDK update.
type CloudflareStep int

const (
	// CloudflareStepUAVersion is step 1: the browser User-Agent and Client
	// Hints the service supports.
	//
	// Send these headers on every request to the protected site. The service
	// retires versions over time: when a later step fails with the error code
	// Cloudflare_UA_NOT_SUPPORTED, run this step again and start the flow over
	// with what it returns.
	CloudflareStepUAVersion CloudflareStep = 1
	// CloudflareStepFirstScript is step 2: it reads the challenge script and
	// builds the first flow payload.
	CloudflareStepFirstScript CloudflareStep = 2
	// CloudflareStepFirstFlow is step 3: it reads the reply to the first flow
	// payload and names the Turnstile page to load. An empty TurnPageURL means
	// the page embeds no Turnstile: go straight to step 8.
	CloudflareStepFirstFlow CloudflareStep = 3
	// CloudflareStepTurnstileScript is step 4: it reads a Turnstile page and
	// builds its first flow payload. The challenge and the standalone Turnstile
	// flows share it.
	CloudflareStepTurnstileScript CloudflareStep = 4
	// CloudflareStepTurnstileFirstFlow is step 5: it reads the reply to the
	// Turnstile first flow payload and names the three probes to fetch.
	CloudflareStepTurnstileFirstFlow CloudflareStep = 5
	// CloudflareStepBigArrayPayload is step 6: it builds the big-array payload
	// from the probe replies.
	CloudflareStepBigArrayPayload CloudflareStep = 6
	// CloudflareStepClickPayload is step 7: the click payload, for when the
	// reply to the big-array payload asks for one.
	//
	// Run it when that reply is at least 12 000 characters long, waiting about
	// a second first, and send the reply to its payload on to step 8 in place
	// of the big-array one. A shorter reply goes straight to step 8.
	CloudflareStepClickPayload CloudflareStep = 7
	// CloudflareStepSmallFlow is step 8: the small-array payload of a challenge
	// page, or the token of a standalone Turnstile challenge. Tell it whether
	// step 7 ran with [CloudflareTask.IsClick].
	//
	// On a challenge page with a Turnstile, first wait until 3 seconds have
	// passed since you started loading the challenge script, or 4 seconds when
	// step 7 ran. A challenge page without a Turnstile sends only the payloads
	// of steps 2 and 3.
	CloudflareStepSmallFlow CloudflareStep = 8
	// CloudflareStepFinalSubmit is step 9: the form a challenge page submits at
	// the end of its flow.
	CloudflareStepFinalSubmit CloudflareStep = 9
	// CloudflareStepTurnstileVersion is step 10: the Turnstile path version
	// (`now_version`) a standalone Turnstile page address is built from.
	//
	// See [CloudflareTask.FirstFlowData5sTurnPageURL] for the address. When step
	// 4 of that flow fails with the error code
	// Cloudflare_TURNSTILE_VERSION_NOT_SUPPORTED, run this step again and
	// rebuild the address.
	CloudflareStepTurnstileVersion CloudflareStep = 10
	// CloudflareStepJSD is step 11: the submission of a JSD or precursor page.
	CloudflareStepJSD CloudflareStep = 11
)

// CloudflareMainBody is what a challenge page carries, read once and sent as
// [CloudflareTask.MainBody] in steps 2, 3, 4 (challenge flow) and 9.
type CloudflareMainBody struct {
	// Payload is the page's `window._cf_chl_opt` as compact JSON, base64-encoded.
	Payload string `json:"payload"`
	// URL is the path of the challenge script the page loads.
	URL string `json:"url"`
	// CH is the `cH` option of `window._cf_chl_opt`.
	CH string `json:"cH"`
	// CUPMDTk is the `cUPMDTk` option of `window._cf_chl_opt`.
	CUPMDTk string `json:"cUPMDTk"`
	// ConcatHistoryReplaceState is the page origin followed by the path the page
	// passes to `history.replaceState`.
	ConcatHistoryReplaceState string `json:"concat_historyReplaceState"`
}

// CloudflareTurnstileScript is the answer to step 4, sent back whole as
// [CloudflareTask.TurnstileScript] in steps 5 and 7.
//
// [CloudflareSolution.TurnstileScript] reads it out of a step 4 answer.
type CloudflareTurnstileScript struct {
	// Payload is the opaque state step 4 returned.
	Payload json.RawMessage `json:"payload"`
	// SecondFlowURL is where the Turnstile flow payloads are posted.
	SecondFlowURL string `json:"second_flow_url"`
	// TurnstileCH is the `cf-chl` header of those posts.
	TurnstileCH string `json:"TurnstilecH"`
	// EncodePayload is the first flow payload step 4 built.
	EncodePayload string `json:"encodePayload"`
}

// CloudflareJsdPage is what a JSD or precursor page carries, sent as
// [CloudflareTask.JsdPage] in step 11.
type CloudflareJsdPage struct {
	// ParamsR is the `r` value of `window.__CF$cv$params`.
	ParamsR string `json:"params_r"`
	// ParamsT is the `t` value of `window.__CF$cv$params`, empty when the page
	// sets none.
	ParamsT string `json:"params_t"`
	// ParamsAPI reports whether `window.__CF$cv$params` has an `api` property.
	ParamsAPI bool `json:"params_api"`
	// ScriptText is the body of the script `main.js` redirects to,
	// base64-encoded.
	ScriptText string `json:"script_text"`
}

// CloudflareTask runs one step of a proxyless Cloudflare challenge
// (CloudFlareTaskProxyless). It runs through the synchronous endpoint.
//
// The service never visits the protected site. Each step answers with what to
// request next, your own client sends that request, and its reply goes into a
// following step. Send those requests with the headers step 1 returns, from a
// client whose TLS fingerprint matches that browser.
//
// One task type serves three challenge flows and two lookups, told apart by
// Step:
//
//   - Lookups: step 1 names the browser to present, step 10 the Turnstile
//     version.
//   - A challenge page runs steps 2 to 9: steps 4 to 7 only when step 3 names a
//     Turnstile page, and step 7 only when Cloudflare asks for a click.
//   - A standalone Turnstile challenge runs steps 4 to 8, step 7 likewise, and
//     step 8 returns the token. Its step 4 sends Action and Cdata, an empty
//     string for one the widget does not set, in place of
//     FirstFlowData5sPayload and MainBody; its step 8 leaves out
//     FirstFlowData5sPayload and Script5sPayload.
//   - A JSD or precursor page runs step 11.
//
// Post the EncodePayload of steps 2, 4, 6 and 7, and of step 8 on a challenge
// page, as the bytes its base64 stands for, with the content type
// application/octet-stream. Step 9's form and step 11's submission go as text.
//
// Each field names the steps that send it. A field left unset is not sent, so
// every step keeps its exact wire shape. Action, Cdata, OkToken, IsClick and
// IsPrecursor are pointers because some steps send them empty or false; set
// them with [Ptr]. Step 6 sends ServerTimingDesc and Status even when they are
// empty.
type CloudflareTask struct {
	// Step is the step to run. Required; leaving it zero sends
	// [CloudflareStepUAVersion], the step every flow starts with.
	Step CloudflareStep `json:"step"`
	// WebsiteURL is the page address, with `/` as its path when it has none:
	// `https://example.com/`, not `https://example.com` (steps 2, 3, 4, 5, 11).
	WebsiteURL string `json:"websiteURL,omitzero"`
	// SecChUaFullVersion is the Sec-CH-UA-Full-Version header step 1 returned
	// (steps 2, 11).
	SecChUaFullVersion string `json:"sec_ch_ua_full_version,omitzero"`
	// FirstScriptText is the challenge script the page loads, base64-encoded
	// (step 2).
	FirstScriptText string `json:"first_script_text,omitzero"`
	// MainBody is what the challenge page carries (steps 2, 3, 4 in the
	// challenge flow, 9).
	MainBody *CloudflareMainBody `json:"main_body,omitzero"`
	// FirstFlow5s is the reply to posting the step 2 payload to its
	// `first_flow_url` (step 3).
	FirstFlow5s string `json:"first_flow_5s,omitzero"`
	// Script5sPayload is the opaque state step 2 returned (steps 3, 8 in the
	// challenge flow, 9).
	Script5sPayload json.RawMessage `json:"script_5s_payload,omitzero"`
	// Script5sFirstFlowURL is the `first_flow_url` step 2 returned (step 3).
	Script5sFirstFlowURL string `json:"script_5s_first_flow_url,omitzero"`
	// TurnstilePage is the Turnstile page, base64-encoded (step 4).
	TurnstilePage string `json:"turnstile_page,omitzero"`
	// FirstFlowData5sPayload is the opaque state step 3 returned (steps 4 and 8
	// in the challenge flow).
	FirstFlowData5sPayload json.RawMessage `json:"first_flow_data_5s_payload,omitzero"`
	// FirstFlowData5sTurnPageURL is the Turnstile page address (steps 4, 5, 7).
	//
	// The challenge flow takes it from step 3's `turnPageUrl`. A standalone
	// Turnstile challenge builds it from step 10's `now_version`, five random
	// characters from `[a-z0-9]` and the widget's site key:
	//
	//	https://challenges.cloudflare.com/cdn-cgi/challenge-platform/h/{now_version}/turnstile/f/av0/rch/{random}/{site_key}/light/fbE/new/normal?lang=auto
	FirstFlowData5sTurnPageURL string `json:"first_flow_data_5s_turnPageUrl,omitzero"`
	// Action is the widget's `action` (step 4 of a standalone Turnstile
	// challenge).
	//
	// That step sends it together with Cdata, as an empty string when the
	// widget sets none. The challenge flow sends neither.
	Action *string `json:"action,omitzero"`
	// Cdata is the widget's `cdata`, sent together with Action (step 4 of a
	// standalone Turnstile challenge).
	Cdata *string `json:"cdata,omitzero"`
	// TurnstileFirstFlow is the reply to posting the step 4 payload to its
	// `second_flow_url` (step 5).
	TurnstileFirstFlow string `json:"turnstile_first_flow,omitzero"`
	// TurnstileScript is the whole answer to step 4 (steps 5, 7).
	TurnstileScript *CloudflareTurnstileScript `json:"turnstile_script,omitzero"`
	// TurnstileFirstFlowDataPayload is the opaque state step 5 returned
	// (step 6).
	TurnstileFirstFlowDataPayload json.RawMessage `json:"turnstile_first_flow_data_payload,omitzero"`
	// PngBase64 is the image at `png_url`, base64-encoded (step 6).
	PngBase64 string `json:"png_base64,omitzero"`
	// ServerTimingDesc is the `desc` of that image's `Server-Timing` header, an
	// empty string when it has none (step 6).
	ServerTimingDesc string `json:"server_timing_desc,omitzero"`
	// OkToken is the `cf-chl-peek` header of `token_url`, an empty string when
	// it is absent (step 6).
	OkToken *string `json:"ok_token,omitzero"`
	// Status is the `cf-chl-request-receipt` header of `status_url`, an empty
	// string when it is absent (step 6).
	Status string `json:"status,omitzero"`
	// TurnstileScriptPayload is the opaque state step 4 returned (steps 6, 8).
	TurnstileScriptPayload json.RawMessage `json:"turnstile_script_payload,omitzero"`
	// BigArrayResponse is the reply to posting the step 6 payload (step 7).
	BigArrayResponse string `json:"big_array_response,omitzero"`
	// BigArrayPayload is the opaque state step 6 returned (steps 7, 8).
	BigArrayPayload json.RawMessage `json:"big_array_payload,omitzero"`
	// SmallFlow is the reply to posting the step 6 payload, or the step 7 one
	// when step 7 ran (step 8).
	SmallFlow string `json:"small_flow,omitzero"`
	// IsClick reports whether step 7 ran, that is whether SmallFlow is the
	// reply to the click payload (step 8).
	IsClick *bool `json:"is_click,omitzero"`
	// SmallArrayResponse is the reply to posting the step 8 payload to
	// `first_flow_url` (step 9).
	SmallArrayResponse string `json:"small_array_response,omitzero"`
	// JsdPage is what the JSD or precursor page carries (step 11).
	JsdPage *CloudflareJsdPage `json:"jsd_page,omitzero"`
	// IsPrecursor reports whether the page loads `/scripts/precursor` rather
	// than `/scripts/jsd` (step 11).
	IsPrecursor *bool `json:"is_precursor,omitzero"`
	// Extra carries parameters this release does not model.
	Extra map[string]any `json:"-"`
}

func (t CloudflareTask) MarshalJSON() ([]byte, error) {
	type wire CloudflareTask
	normalized := wire(t)
	if normalized.Step == 0 {
		normalized.Step = CloudflareStepUAVersion
	}
	extra := t.Extra
	if normalized.Step == CloudflareStepBigArrayPayload {
		// Step 6 takes what the probes answered, an empty string included, which
		// omitzero drops. A value the task sets still wins over these.
		extra = map[string]any{"server_timing_desc": "", "status": ""}
		maps.Copy(extra, t.Extra)
	}
	return marshalWithExtra(normalized, extra)
}

var (
	_ json.Marshaler = Cloudflare5sTask{}
	_ json.Marshaler = CloudflareTurnstileTask{}
	_ json.Marshaler = CloudflareTask{}
)
