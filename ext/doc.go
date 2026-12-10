// Package ext extends the EzCaptchaSolver task API with workflows: calls that
// run the whole flow around a task type in one go — fetching the protected
// pages, chaining the steps of the task, and submitting the answer.
//
// The DataDome workflow is a function that takes the
// [ezcapsolver.EzCapSolverClient] its API calls go through:
//
//	cookie, err := ext.SolveDataDomeChallenge(ctx, client, &ext.DataDomeChallenge{
//	    TargetURL: "https://example.com/signup",
//	    UserAgent: userAgent,
//	    Proxy:     "http://user:pass@host:port",
//	})
//
// The Cloudflare workflows keep what the service names for the runs after, so
// they hang off a value built once per client and shared. They send every
// request through an lkrequest session you build:
//
//	cloudflare := ext.NewCloudflare(client)
//	clearance, err := cloudflare.SolveChallenge(ctx, session, websiteURL, html)
//	token, err := cloudflare.SolveTurnstileChallenge(ctx, session, websiteURL, websiteKey, "", "")
//
// # Platforms
//
// The browser side of a workflow runs on lkrequest, an HTTP client with
// browser TLS fingerprints. It is a native library, embedded for darwin/arm64,
// linux/amd64 and windows/amd64; on other platforms this package does not
// build. Importing the package loads the library when the program starts, and
// a failure to load it panics. The ezcapsolver package does not depend on it,
// so a program that does not import ext neither builds nor loads it.
package ext
