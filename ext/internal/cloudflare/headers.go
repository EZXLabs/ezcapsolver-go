package cloudflare

// The headers of every browser-side request.
//
// Cloudflare compares what each request claims against how it is sent, so
// every header set here is the reference flow's dict for that request, in its
// order, and the session sends each one in exactly that order.

import "strconv"

const (
	// acceptEncoding is the Accept-Encoding Chrome sends.
	acceptEncoding = "gzip, deflate, br, zstd"
	// documentAccept is the Accept of the final challenge submission, a
	// document navigation.
	documentAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp," +
		"image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7"
	// frameAccept is the Accept of loading a Turnstile frame.
	frameAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,image/jxl,image/avif," +
		"image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7"
	// imageAccept is the Accept of the probe image.
	imageAccept = "image/jxl,image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8"
	// flowContentType is the content type of every challenge payload post.
	flowContentType = "text/plain;charset=UTF-8"
	// formContentType is the content type of the final challenge submission.
	formContentType = "application/x-www-form-urlencoded"
	// platform is the Sec-CH-UA-Platform the reference flow fixes.
	platform = `"Windows"`
	// bitness is the Sec-CH-UA-Bitness the reference flow fixes.
	bitness = `"64"`
	// arch is the Sec-CH-UA-Arch the reference flow fixes.
	arch = `"x86"`
	// model is the Sec-CH-UA-Model the reference flow fixes.
	model = `""`
	// mobile is the Sec-CH-UA-Mobile the reference flow fixes.
	mobile = "?0"
)

// Identity is the browser a run presents itself as: the headers step 1 named.
type Identity struct {
	UserAgent              string
	SecChUa                string
	SecChUaFullVersion     string
	SecChUaFullVersionList string
	AcceptLanguage         string
	SecChUaPlatformVersion string
}

// Header is one request header. Headers travel as a slice because each request
// sends them in a fixed order.
type Header struct {
	Name, Value string
}

// ChallengeScript is the header set of loading the challenge script
// (`get_5s_script`).
func (id Identity) ChallengeScript(referer string) []Header {
	return []Header{
		{"sec-ch-ua-full-version-list", id.SecChUaFullVersionList},
		{"sec-ch-ua-platform", platform},
		{"sec-ch-ua", id.SecChUa},
		{"sec-ch-ua-bitness", bitness},
		{"sec-ch-ua-model", model},
		{"sec-ch-ua-mobile", mobile},
		{"sec-ch-ua-arch", arch},
		{"sec-ch-ua-full-version", id.SecChUaFullVersion},
		{"user-agent", id.UserAgent},
		{"sec-ch-ua-platform-version", id.SecChUaPlatformVersion},
		{"accept", "*/*"},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "no-cors"},
		{"sec-fetch-dest", "script"},
		{"referer", referer},
		{"accept-encoding", acceptEncoding},
		{"accept-language", id.AcceptLanguage},
	}
}

// ChallengeFlow is the header set of posting a payload to the challenge
// `first_flow_url` (`get_5s_first_flow`, `post_small_array_payload`).
func (id Identity) ChallengeFlow(body, cH, origin, referer string) []Header {
	return []Header{
		{"content-length", strconv.Itoa(len(body))},
		{"sec-ch-ua-full-version-list", id.SecChUaFullVersionList},
		{"sec-ch-ua-platform", platform},
		{"sec-ch-ua", id.SecChUa},
		{"sec-ch-ua-bitness", bitness},
		{"cf-chl-ra", "0"},
		{"sec-ch-ua-mobile", mobile},
		{"sec-ch-ua-model", model},
		{"sec-ch-ua-arch", arch},
		{"sec-ch-ua-full-version", id.SecChUaFullVersion},
		{"user-agent", id.UserAgent},
		{"content-type", flowContentType},
		{"cf-chl", cH},
		{"sec-ch-ua-platform-version", id.SecChUaPlatformVersion},
		{"accept", "*/*"},
		{"origin", origin},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "cors"},
		{"sec-fetch-dest", "empty"},
		{"referer", referer},
		{"accept-encoding", acceptEncoding},
		{"accept-language", id.AcceptLanguage},
		// Where the jar's cookies go: lkrequest merges them into this
		// explicit, empty Cookie header.
		{"cookie", ""},
		{"priority", "u=1, i"},
	}
}

// TurnstilePage is the header set of loading a Turnstile frame
// (`get_turnstile_page`).
func (id Identity) TurnstilePage(referer string) []Header {
	return []Header{
		{"sec-ch-ua", id.SecChUa},
		{"sec-ch-ua-mobile", mobile},
		{"sec-ch-ua-platform", platform},
		{"upgrade-insecure-requests", "1"},
		{"user-agent", id.UserAgent},
		{"accept", frameAccept},
		{"sec-fetch-site", "cross-site"},
		{"sec-fetch-mode", "navigate"},
		{"sec-fetch-user", "?1"},
		{"sec-fetch-dest", "iframe"},
		{"sec-fetch-storage-access", "active"},
		{"referer", referer},
		{"accept-encoding", acceptEncoding},
		{"accept-language", id.AcceptLanguage},
		{"priority", "u=0, i"},
	}
}

// TurnstileFlow is the header set of posting a payload to the Turnstile
// `second_flow_url`.
//
// cookieSlot adds the empty Cookie header the reference flow sends on the first
// flow and click posts (`get_turnstile_first_flow`,
// `post_click_array_payload`) but not on the big-array one
// (`post_big_array_payload`).
func (id Identity) TurnstileFlow(body, turnstileCH, referer string, cookieSlot bool) []Header {
	headers := []Header{
		{"content-length", strconv.Itoa(len(body))},
		{"sec-ch-ua-platform", platform},
		{"user-agent", id.UserAgent},
		{"sec-ch-ua", id.SecChUa},
		{"content-type", flowContentType},
		{"cf-chl", turnstileCH},
		{"cf-chl-ra", "0"},
		{"sec-ch-ua-mobile", mobile},
		{"accept", "*/*"},
		{"origin", ChallengesOrigin},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "cors"},
		{"sec-fetch-dest", "empty"},
		{"sec-fetch-storage-access", "active"},
		{"referer", referer},
		{"accept-encoding", acceptEncoding},
		{"accept-language", id.AcceptLanguage},
	}
	if cookieSlot {
		headers = append(headers, Header{"cookie", ""})
	}
	return append(headers, Header{"priority", "u=1, i"})
}

// StatusProbe is the header set of probing `status_url` (`get_status`).
func (id Identity) StatusProbe() []Header {
	return []Header{
		{"cache-control", "max-age=0"},
		{"user-agent", id.UserAgent},
		{"accept", "*/*"},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "cors"},
		{"sec-fetch-dest", "empty"},
		{"accept-encoding", acceptEncoding},
		{"accept-language", id.AcceptLanguage},
		{"priority", "u=1, i"},
	}
}

// ImageProbe is the header set of fetching the probe image at `png_url`
// (`get_png`).
func (id Identity) ImageProbe(referer string) []Header {
	return []Header{
		{"sec-ch-ua-platform", platform},
		{"user-agent", id.UserAgent},
		{"sec-ch-ua", id.SecChUa},
		{"sec-ch-ua-mobile", mobile},
		{"accept", imageAccept},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "no-cors"},
		{"sec-fetch-dest", "image"},
		{"sec-fetch-storage-access", "active"},
		{"referer", referer},
		{"accept-encoding", acceptEncoding},
		{"accept-language", id.AcceptLanguage},
		{"priority", "i"},
	}
}

// TokenProbe is the header set of probing `token_url` for its `cf-chl-peek`
// header (`get_ok_token`).
func (id Identity) TokenProbe() []Header {
	return []Header{
		{"pragma", "no-cache"},
		{"cache-control", "no-cache"},
		{"sec-ch-ua-platform", platform},
		{"user-agent", id.UserAgent},
		{"sec-ch-ua", id.SecChUa},
		{"sec-ch-ua-mobile", mobile},
		{"accept", "*/*"},
		{"origin", ChallengesOrigin},
		{"sec-fetch-site", "same-site"},
		{"sec-fetch-mode", "cors"},
		{"sec-fetch-dest", "empty"},
		{"accept-encoding", acceptEncoding},
		{"accept-language", id.AcceptLanguage},
		{"priority", "u=1, i"},
	}
}

// ChallengeSubmit is the header set of the final challenge submission, a form
// posted back to the page (`send_hash`).
func (id Identity) ChallengeSubmit(body, origin, referer string) []Header {
	return []Header{
		{"content-length", strconv.Itoa(len(body))},
		{"cache-control", "max-age=0"},
		{"sec-ch-ua", id.SecChUa},
		{"sec-ch-ua-mobile", mobile},
		{"sec-ch-ua-full-version", id.SecChUaFullVersion},
		{"sec-ch-ua-arch", arch},
		{"sec-ch-ua-platform", platform},
		{"sec-ch-ua-platform-version", id.SecChUaPlatformVersion},
		{"sec-ch-ua-model", model},
		{"sec-ch-ua-bitness", bitness},
		{"sec-ch-ua-full-version-list", id.SecChUaFullVersionList},
		{"origin", origin},
		{"content-type", formContentType},
		{"upgrade-insecure-requests", "1"},
		{"user-agent", id.UserAgent},
		{"accept", documentAccept},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "navigate"},
		{"sec-fetch-user", "?1"},
		{"sec-fetch-dest", "document"},
		{"referer", referer},
		{"accept-encoding", acceptEncoding},
		{"accept-language", id.AcceptLanguage},
		{"cookie", ""},
		{"priority", "u=0, i"},
	}
}

// JSDScript is the header set of loading the JSD or precursor script
// (`scrawl_jsd_page`).
func (id Identity) JSDScript() []Header {
	return []Header{
		{"sec-ch-ua-platform", platform},
		{"user-agent", id.UserAgent},
		{"sec-ch-ua", id.SecChUa},
		{"sec-ch-ua-mobile", mobile},
		{"accept", "*/*"},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "no-cors"},
		{"sec-fetch-dest", "script"},
		{"accept-encoding", acceptEncoding},
		{"accept-language", id.AcceptLanguage},
	}
}

// JSDSubmit is the header set of posting the JSD submission to `finally_url`
// (`solve_jsd`).
func (id Identity) JSDSubmit(origin string) []Header {
	return []Header{
		{"sec-ch-ua-platform", platform},
		{"user-agent", id.UserAgent},
		{"sec-ch-ua", id.SecChUa},
		{"content-type", flowContentType},
		{"sec-ch-ua-mobile", mobile},
		{"accept", "*/*"},
		{"origin", origin},
		{"sec-fetch-site", "same-origin"},
		{"sec-fetch-mode", "cors"},
		{"sec-fetch-dest", "empty"},
		{"accept-encoding", acceptEncoding},
		{"accept-language", id.AcceptLanguage},
		{"priority", "u=1, i"},
	}
}
