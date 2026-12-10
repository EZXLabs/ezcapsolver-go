package cloudflare

import (
	"slices"
	"testing"
)

// ua157 is the User-Agent of Chrome 157.
const ua157 = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36"

// testIdentity is a browser identity as step 1 returns it.
func testIdentity() Identity {
	return Identity{
		UserAgent:              ua157,
		SecChUa:                `"Chromium";v="157"`,
		SecChUaFullVersion:     `"157.0.0.0"`,
		SecChUaFullVersionList: `"Chromium";v="157.0.0.0"`,
		AcceptLanguage:         "en-US,en;q=0.9",
		SecChUaPlatformVersion: `"15.0.0"`,
	}
}

// names returns the header names, in the order they are sent.
func names(headers []Header) []string {
	listed := make([]string, len(headers))
	for index, header := range headers {
		listed[index] = header.Name
	}
	return listed
}

// value returns the value of one header, and whether it is there.
func value(headers []Header, name string) (string, bool) {
	for _, header := range headers {
		if header.Name == name {
			return header.Value, true
		}
	}
	return "", false
}

// referenceHeaderSets pairs each header set with the reference flow function
// it copies, and that function's header names in order.
func referenceHeaderSets() []struct {
	reference string
	headers   []Header
	want      []string
} {
	id := testIdentity()
	site, page := "https://example.com", "https://example.com/"
	return []struct {
		reference string
		headers   []Header
		want      []string
	}{
		{
			reference: "get_5s_script",
			headers:   id.ChallengeScript(page),
			want: []string{
				"sec-ch-ua-full-version-list", "sec-ch-ua-platform", "sec-ch-ua",
				"sec-ch-ua-bitness", "sec-ch-ua-model", "sec-ch-ua-mobile",
				"sec-ch-ua-arch", "sec-ch-ua-full-version", "user-agent",
				"sec-ch-ua-platform-version", "accept", "sec-fetch-site",
				"sec-fetch-mode", "sec-fetch-dest", "referer",
				"accept-encoding", "accept-language",
			},
		},
		{
			reference: "get_5s_first_flow / post_small_array_payload",
			headers:   id.ChallengeFlow("body", "ch", site, page),
			want: []string{
				"content-length", "sec-ch-ua-full-version-list", "sec-ch-ua-platform",
				"sec-ch-ua", "sec-ch-ua-bitness", "cf-chl-ra",
				"sec-ch-ua-mobile", "sec-ch-ua-model", "sec-ch-ua-arch",
				"sec-ch-ua-full-version", "user-agent", "content-type",
				"cf-chl", "sec-ch-ua-platform-version", "accept",
				"origin", "sec-fetch-site", "sec-fetch-mode",
				"sec-fetch-dest", "referer", "accept-encoding",
				"accept-language", "cookie", "priority",
			},
		},
		{
			reference: "get_turnstile_page",
			headers:   id.TurnstilePage(page),
			want: []string{
				"sec-ch-ua", "sec-ch-ua-mobile", "sec-ch-ua-platform",
				"upgrade-insecure-requests", "user-agent", "accept",
				"sec-fetch-site", "sec-fetch-mode", "sec-fetch-user",
				"sec-fetch-dest", "sec-fetch-storage-access", "referer",
				"accept-encoding", "accept-language", "priority",
			},
		},
		{
			reference: "get_turnstile_first_flow / post_click_array_payload",
			headers:   id.TurnstileFlow("body", "ts-ch", page, true),
			want: []string{
				"content-length", "sec-ch-ua-platform", "user-agent",
				"sec-ch-ua", "content-type", "cf-chl",
				"cf-chl-ra", "sec-ch-ua-mobile", "accept",
				"origin", "sec-fetch-site", "sec-fetch-mode",
				"sec-fetch-dest", "sec-fetch-storage-access", "referer",
				"accept-encoding", "accept-language", "cookie",
				"priority",
			},
		},
		{
			reference: "post_big_array_payload",
			headers:   id.TurnstileFlow("body", "ts-ch", page, false),
			want: []string{
				"content-length", "sec-ch-ua-platform", "user-agent",
				"sec-ch-ua", "content-type", "cf-chl",
				"cf-chl-ra", "sec-ch-ua-mobile", "accept",
				"origin", "sec-fetch-site", "sec-fetch-mode",
				"sec-fetch-dest", "sec-fetch-storage-access", "referer",
				"accept-encoding", "accept-language", "priority",
			},
		},
		{
			reference: "get_status",
			headers:   id.StatusProbe(),
			want: []string{
				"cache-control", "user-agent", "accept",
				"sec-fetch-site", "sec-fetch-mode", "sec-fetch-dest",
				"accept-encoding", "accept-language", "priority",
			},
		},
		{
			reference: "get_png",
			headers:   id.ImageProbe(page),
			want: []string{
				"sec-ch-ua-platform", "user-agent", "sec-ch-ua",
				"sec-ch-ua-mobile", "accept", "sec-fetch-site",
				"sec-fetch-mode", "sec-fetch-dest", "sec-fetch-storage-access",
				"referer", "accept-encoding", "accept-language",
				"priority",
			},
		},
		{
			reference: "get_ok_token",
			headers:   id.TokenProbe(),
			want: []string{
				"pragma", "cache-control", "sec-ch-ua-platform",
				"user-agent", "sec-ch-ua", "sec-ch-ua-mobile",
				"accept", "origin", "sec-fetch-site",
				"sec-fetch-mode", "sec-fetch-dest", "accept-encoding",
				"accept-language", "priority",
			},
		},
		{
			reference: "send_hash",
			headers:   id.ChallengeSubmit("md=1", site, page),
			want: []string{
				"content-length", "cache-control", "sec-ch-ua",
				"sec-ch-ua-mobile", "sec-ch-ua-full-version", "sec-ch-ua-arch",
				"sec-ch-ua-platform", "sec-ch-ua-platform-version", "sec-ch-ua-model",
				"sec-ch-ua-bitness", "sec-ch-ua-full-version-list", "origin",
				"content-type", "upgrade-insecure-requests", "user-agent",
				"accept", "sec-fetch-site", "sec-fetch-mode",
				"sec-fetch-user", "sec-fetch-dest", "referer",
				"accept-encoding", "accept-language", "cookie",
				"priority",
			},
		},
		{
			reference: "scrawl_jsd_page",
			headers:   id.JSDScript(),
			want: []string{
				"sec-ch-ua-platform", "user-agent", "sec-ch-ua",
				"sec-ch-ua-mobile", "accept", "sec-fetch-site",
				"sec-fetch-mode", "sec-fetch-dest", "accept-encoding",
				"accept-language",
			},
		},
		{
			reference: "solve_jsd",
			headers:   id.JSDSubmit(site),
			want: []string{
				"sec-ch-ua-platform", "user-agent", "sec-ch-ua",
				"content-type", "sec-ch-ua-mobile", "accept",
				"origin", "sec-fetch-site", "sec-fetch-mode",
				"sec-fetch-dest", "accept-encoding", "accept-language",
				"priority",
			},
		},
	}
}

func TestEachHeaderSetMatchesTheReferenceOrder(t *testing.T) {
	for _, set := range referenceHeaderSets() {
		if got := names(set.headers); !slices.Equal(got, set.want) {
			t.Errorf("%s\n got: %v\nwant: %v", set.reference, got, set.want)
		}
	}
}

func TestFlowPostsCarryTheChallengeHeaderAndBodyLength(t *testing.T) {
	id := testIdentity()
	flow := id.ChallengeFlow("abc", "ch", "https://example.com", "https://example.com/")
	for name, want := range map[string]string{
		"content-length":              "3",
		"cf-chl":                      "ch",
		"cookie":                      "",
		"origin":                      "https://example.com",
		"referer":                     "https://example.com/",
		"sec-ch-ua-full-version-list": id.SecChUaFullVersionList,
	} {
		if got, present := value(flow, name); !present || got != want {
			t.Errorf("%s: got %q, %v; want %q", name, got, present, want)
		}
	}

	// The length counts bytes, as the reference flow's encoded body does.
	multibyte := id.ChallengeFlow("\u00e9", "ch", "https://example.com", "https://example.com/")
	if got, _ := value(multibyte, "content-length"); got != "2" {
		t.Errorf("content-length of a two-byte body: got %q", got)
	}

	bigArray := id.TurnstileFlow("abcd", "ts-ch", "https://example.com/", false)
	if _, present := value(bigArray, "cookie"); present {
		t.Error("the big-array post has no cookie slot")
	}
	for name, want := range map[string]string{
		"cf-chl":     "ts-ch",
		"origin":     "https://challenges.cloudflare.com",
		"user-agent": ua157,
	} {
		if got, _ := value(bigArray, name); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}
