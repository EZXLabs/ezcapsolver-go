//go:build ignore

// Get a Cloudflare Turnstile token step by step, without a proxy.
//
// Task type: `CloudFlareTaskProxyless`
//
// The service never visits the site here. Every step runs through the
// synchronous endpoint and answers with what to request next; your own client
// sends those requests, with the headers from step 1 and a TLS fingerprint that
// matches that browser. This file walks the standalone Turnstile flow, the
// shortest of the three:
//
//  1. Steps 1 and 10 return the browser to impersonate and the Turnstile path
//     version. Run them again when a later step reports either unsupported.
//  2. Load the Turnstile page, built from that version and the site key, and
//     send it to step 4. Post the bytes its EncodePayload stands for (it is
//     base64) to SecondFlowURL as application/octet-stream, with TurnstileCH as
//     the `cf-chl` header.
//  3. Step 5 reads the reply and names three probes. Fetch them, then step 6
//     builds the big-array payload; post it the same way.
//  4. A reply of 12 000 characters or more needs step 7's click payload, whose
//     reply then stands in for it.
//  5. Step 8 turns the last reply into the token, told whether step 7 ran.
//
// A challenge page runs steps 2 to 9 around the same core, and a JSD or
// precursor page takes step 11 alone; CloudflareTask describes both.
//
//	go run examples/cloudflare/cloudflare_task_proxyless.go
package main

import (
	"context"
	"fmt"
	"log"
	"math/rand/v2"
	"time"
	"unicode/utf8"

	"github.com/EZXLabs/ezcapsolver-go"
)

const (
	// websiteURL is the page the widget sits on, with `/` as its path.
	websiteURL = "https://example.com/"
	// websiteKey is the widget's site key.
	websiteKey = "0x4AAAAAAA..."
	// action is the widget's action; an empty string when it sets none.
	action = "login"
	// cdata is the widget's cdata; an empty string when it sets none.
	cdata = ""
	// clickThreshold is the reply length, in characters, from which step 7 is
	// needed.
	clickThreshold = 12_000
)

// What your own client captures between the steps.
const (
	// turnstilePageB64 is the Turnstile page, base64-encoded.
	turnstilePageB64 = "base64_encoded_turnstile_page"
	// firstFlowReply is the reply to posting step 4's payload.
	firstFlowReply = "reply_to_the_step_4_payload"
	// pngB64 is the image at PngURL, base64-encoded.
	pngB64 = "base64_encoded_png"
	// serverTimingDesc is the `desc` of the image's `Server-Timing` header; an
	// empty string when it has none.
	serverTimingDesc = ""
	// okToken is the `cf-chl-peek` header of TokenURL; an empty string when it
	// is absent.
	okToken = ""
	// probeStatus is the `cf-chl-request-receipt` header of StatusURL; an empty
	// string when it is absent.
	probeStatus = ""
	// bigArrayReply is the reply to posting step 6's payload.
	bigArrayReply = "reply_to_the_step_6_payload"
	// clickReply is the reply to posting step 7's payload.
	clickReply = "reply_to_the_step_7_payload"
)

func main() {
	ctx := context.Background()

	client, err := ezcapsolver.NewClient(ezcapsolver.WithClientKey("YOUR_API_KEY"))
	if err != nil {
		log.Fatal(err)
	}

	// Steps 1 and 10: the browser to impersonate, and the Turnstile version.
	browser, err := client.SyncSolveCloudFlareTaskProxyless(ctx, &ezcapsolver.CloudflareTask{
		Step: ezcapsolver.CloudflareStepUAVersion,
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("User-Agent: %s\n", browser.Solution.UserAgent)
	version, err := client.SyncSolveCloudFlareTaskProxyless(ctx, &ezcapsolver.CloudflareTask{
		Step: ezcapsolver.CloudflareStepTurnstileVersion,
	})
	if err != nil {
		log.Fatal(err)
	}
	nowVersion := version.Solution.NowVersion

	// Load this page with your own client, then hand it to step 4.
	pageURL := fmt.Sprintf("https://challenges.cloudflare.com/cdn-cgi/challenge-platform/h/%s"+
		"/turnstile/f/av0/rch/%s/%s/light/fbE/new/normal?lang=auto",
		nowVersion, randomSegment(), websiteKey)
	scriptAnswer, err := client.SyncSolveCloudFlareTaskProxyless(ctx, &ezcapsolver.CloudflareTask{
		Step:                       ezcapsolver.CloudflareStepTurnstileScript,
		WebsiteURL:                 websiteURL,
		TurnstilePage:              turnstilePageB64,
		FirstFlowData5sTurnPageURL: pageURL,
		// Both go out, even when the widget sets neither.
		Action: ezcapsolver.Ptr(action),
		Cdata:  ezcapsolver.Ptr(cdata),
	})
	if err != nil {
		log.Fatal(err)
	}
	script, ok := scriptAnswer.Solution.TurnstileScript()
	if !ok {
		log.Fatal("step 4 left out part of the Turnstile script")
	}
	// Post the bytes script.EncodePayload stands for (base64-decode it) to this
	// URL, with script.TurnstileCH as the `cf-chl` header.
	fmt.Printf("Flow URL:   %s\n", script.SecondFlowURL)

	// Step 5: what to probe before the big-array payload.
	probes, err := client.SyncSolveCloudFlareTaskProxyless(ctx, &ezcapsolver.CloudflareTask{
		Step:                       ezcapsolver.CloudflareStepTurnstileFirstFlow,
		WebsiteURL:                 websiteURL,
		TurnstileFirstFlow:         firstFlowReply,
		FirstFlowData5sTurnPageURL: pageURL,
		TurnstileScript:            &script,
	})
	if err != nil {
		log.Fatal(err)
	}
	// Fetch PngURL, TokenURL and StatusURL for the next four values.
	fmt.Printf("Image:      %s\n", probes.Solution.PngURL)

	// Step 6: the big-array payload, posted the same way as step 4's.
	bigArray, err := client.SyncSolveCloudFlareTaskProxyless(ctx, &ezcapsolver.CloudflareTask{
		Step:                          ezcapsolver.CloudflareStepBigArrayPayload,
		TurnstileFirstFlowDataPayload: probes.Solution.Payload,
		PngBase64:                     pngB64,
		ServerTimingDesc:              serverTimingDesc,
		OkToken:                       ezcapsolver.Ptr(okToken),
		Status:                        probeStatus,
		TurnstileScriptPayload:        script.Payload,
	})
	if err != nil {
		log.Fatal(err)
	}

	// Step 7, only for a long reply: a click payload, whose reply stands in.
	lastReply := bigArrayReply
	clicked := utf8.RuneCountInString(bigArrayReply) >= clickThreshold
	if clicked {
		time.Sleep(time.Second)
		click, err := client.SyncSolveCloudFlareTaskProxyless(ctx, &ezcapsolver.CloudflareTask{
			Step:                       ezcapsolver.CloudflareStepClickPayload,
			BigArrayResponse:           bigArrayReply,
			BigArrayPayload:            bigArray.Solution.Payload,
			FirstFlowData5sTurnPageURL: pageURL,
			TurnstileScript:            &script,
		})
		if err != nil {
			log.Fatal(err)
		}
		// Post it the same way, and carry on with its reply.
		fmt.Printf("Click:      %d characters\n", len(click.Solution.EncodePayload))
		lastReply = clickReply
	}

	// Step 8: the token, from the last reply and whether step 7 ran.
	token, err := client.SyncSolveCloudFlareTaskProxyless(ctx, &ezcapsolver.CloudflareTask{
		Step:                   ezcapsolver.CloudflareStepSmallFlow,
		SmallFlow:              lastReply,
		IsClick:                ezcapsolver.Ptr(clicked),
		TurnstileScriptPayload: script.Payload,
		BigArrayPayload:        bigArray.Solution.Payload,
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Token:      %.64s...\n", token.Solution.EncodePayload)

	balance, err := client.Balance(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Balance:    %v\n", balance)
}

// randomSegment returns five characters from `[a-z0-9]`: the random segment of a
// Turnstile page address.
func randomSegment() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	segment := make([]byte, 5)
	for i := range segment {
		segment[i] = alphabet[rand.IntN(len(alphabet))]
	}
	return string(segment)
}
