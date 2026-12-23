package ai

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of auth/oauth/pkce.ts, device-code.ts, and oauth-page.ts.

// PKCEPair is one PKCE verifier/challenge pair.
type PKCEPair struct {
	Verifier  string
	Challenge string
}

// GeneratePKCE generates a PKCE verifier and its S256 challenge (upstream
// generatePKCE).
func GeneratePKCE() (PKCEPair, error) {
	verifierBytes := make([]byte, 32)
	if _, err := rand.Read(verifierBytes); err != nil {
		return PKCEPair{}, err
	}
	verifier := base64.RawURLEncoding.EncodeToString(verifierBytes)
	sum := sha256.Sum256([]byte(verifier))
	return PKCEPair{Verifier: verifier, Challenge: base64.RawURLEncoding.EncodeToString(sum[:])}, nil
}

// Device flow messages and intervals (upstream device-code.ts).
const (
	DeviceCodeCancelMessage   = "Login cancelled"
	DeviceCodeTimeoutMessage  = "Device flow timed out"
	DeviceCodeSlowDownMessage = "Device flow timed out after one or more slow_down responses. " +
		"This is often caused by clock drift in WSL or VM environments. " +
		"Please sync or restart the VM clock and try again."
	deviceCodeMinimumIntervalMS         = 1000
	deviceCodeDefaultIntervalSeconds    = 5
	deviceCodeSlowDownIntervalIncrement = 5 * time.Second
)

// OAuthDeviceCodePollResult is one poll outcome.
type OAuthDeviceCodePollResult[T any] struct {
	Status string // "pending" | "slow_down" | "failed" | "complete"
	// Message is set on "failed".
	Message string
	// IntervalSeconds is set on "slow_down" when the server provided one. It is a
	// float64 because the reference reads a JavaScript `number` and multiplies by
	// 1000 before flooring, so `interval: 2.7` polls every 2700 ms (D759).
	IntervalSeconds *float64
	// Value is set on "complete".
	Value T
}

// deviceCodeIntervalDuration converts server-provided seconds without
// overflowing, preserving the setTimeout-compatible sleep range.
func deviceCodeIntervalDuration(intervalSeconds int) time.Duration {
	return deviceCodeIntervalDurationFromSeconds(float64(intervalSeconds))
}

// deviceCodeIntervalDurationFromSeconds is the reference's shape: a JavaScript
// `number` of seconds multiplied by 1000 and floored, clamped up to the 1 s
// minimum (device-code.ts:52-53, :85-86). The multiply happens BEFORE the floor,
// so a fractional interval keeps its fraction (D759).
func deviceCodeIntervalDurationFromSeconds(intervalSeconds float64) time.Duration {
	if math.IsNaN(intervalSeconds) || intervalSeconds < 1 {
		return deviceCodeMinimumIntervalMS * time.Millisecond
	}
	if intervalSeconds > float64(jsnum.MaxTimeoutMS)/1000 {
		// Preserve an above-range delay until the setTimeout-compatible sleep
		// clamps it; multiplying an arbitrary server number can overflow.
		return time.Duration(jsnum.MaxTimeoutMS+1) * time.Millisecond
	}
	milliseconds := int64(math.Floor(intervalSeconds * 1000))
	return max(time.Duration(milliseconds)*time.Millisecond, deviceCodeMinimumIntervalMS*time.Millisecond)
}

// deviceCodeSleep is the poll loop's sleep. RFC 8628's interval is in whole
// seconds and is floored at one, so a flow that polls a few times costs real
// seconds; the OAuth tests assert which polls happen, never how long they take,
// and they swap this for a millisecond sleep (fastDeviceCodeFlows) instead of
// spending ~25 s of the suite asleep.
var deviceCodeSleep = AbortableSleep

// deviceCodeNow is the poll loop's clock, injectable with deviceCodeSleep so
// tests can expire a flow without waiting for it.
var deviceCodeNow = time.Now

// oauthRetrySleep is the backoff sleep of the OAuth retry loops (the Copilot
// rate-limit retry and the Kimi refresh). The requested delay is production
// behavior under test, so the tests record the schedule and return instead of
// sleeping it.
var oauthRetrySleep = AbortableSleep

// OAuthDeviceCodePollOptions configure PollOAuthDeviceCodeFlow.
type OAuthDeviceCodePollOptions[T any] struct {
	IntervalSeconds     *float64
	ExpiresInSeconds    *int
	WaitBeforeFirstPoll bool
	Poll                func() (OAuthDeviceCodePollResult[T], error)
	Ctx                 context.Context
}

// AbortableSleep sleeps until the duration elapses or the context is done
// (upstream abortableSleep).
func AbortableSleep(ctx context.Context, duration time.Duration, cancelMessage string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return errors.New(cancelMessage)
		}
	}
	timer := time.NewTimer(jsnum.TimeoutDuration(duration.Milliseconds()))
	defer timer.Stop()
	if ctx == nil {
		<-timer.C
		return nil
	}
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return errors.New(cancelMessage)
	}
}

// PollOAuthDeviceCodeFlow polls a device-code flow until it completes
// (upstream pollOAuthDeviceCodeFlow), applying RFC 8628 slow_down semantics.
func PollOAuthDeviceCodeFlow[T any](options OAuthDeviceCodePollOptions[T]) (T, error) {
	var zero T
	startedAt := deviceCodeNow()
	hasExpiration := options.ExpiresInSeconds != nil
	expiresInSeconds := int64(0)
	if hasExpiration {
		expiresInSeconds = int64(*options.ExpiresInSeconds)
	}
	intervalSeconds := float64(deviceCodeDefaultIntervalSeconds)
	if options.IntervalSeconds != nil {
		intervalSeconds = *options.IntervalSeconds
	}
	interval := deviceCodeIntervalDurationFromSeconds(intervalSeconds)

	slowDownResponses := 0
	remaining := func() (time.Duration, bool) {
		if !hasExpiration {
			return time.Duration(1) << 62, true
		}
		elapsed := max(deviceCodeNow().Sub(startedAt), 0)
		elapsedSeconds := int64(elapsed / time.Second)
		if elapsedSeconds >= expiresInSeconds {
			return 0, false
		}
		secondsLeft := expiresInSeconds - elapsedSeconds
		maxSeconds := (math.MaxInt64 / int64(time.Second))
		if secondsLeft > maxSeconds {
			return time.Duration(math.MaxInt64), true
		}
		left := time.Duration(secondsLeft)*time.Second - elapsed%time.Second
		return left, left > 0
	}
	if options.WaitBeforeFirstPoll {
		if left, ok := remaining(); ok {
			wait := min(left, interval)
			if err := deviceCodeSleep(options.Ctx, wait, DeviceCodeCancelMessage); err != nil {
				return zero, err
			}
		}
	}

	for {
		if left, ok := remaining(); !ok || left <= 0 {
			break
		}
		if options.Ctx != nil && options.Ctx.Err() != nil {
			return zero, errors.New(DeviceCodeCancelMessage)
		}
		result, err := options.Poll()
		if err != nil {
			return zero, err
		}
		switch result.Status {
		case "complete":
			return result.Value, nil
		case "failed":
			return zero, errors.New(result.Message)
		case "slow_down":
			slowDownResponses++
			if result.IntervalSeconds != nil && *result.IntervalSeconds > 0 {
				interval = deviceCodeIntervalDurationFromSeconds(*result.IntervalSeconds)
			} else {
				interval += deviceCodeSlowDownIntervalIncrement
			}
		}

		left, ok := remaining()
		if !ok || left <= 0 {
			break
		}
		wait := min(left, interval)
		if err := deviceCodeSleep(options.Ctx, wait, DeviceCodeCancelMessage); err != nil {
			return zero, err
		}
	}
	if slowDownResponses > 0 {
		return zero, errors.New(DeviceCodeSlowDownMessage)
	}
	return zero, errors.New(DeviceCodeTimeoutMessage)
}

// oauthLogoSVG is the OAuth callback page logo (upstream LOGO_SVG, the coloured
// mark from 233f17440).
const oauthLogoSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 800 800" aria-hidden="true"><path fill="#F09082" d="M165.29 165.29H517.36V400H400V282.65H165.29Z"/><path fill="#4D9ABF" d="M165.29 282.65H282.65V400H400V517.36H282.65V634.72H165.29Z"/><path fill="#F1BE58" d="M517.36 400H634.72V634.72H517.36Z"/></svg>`

// OAuthPageStyle is the landing page's inline stylesheet (light or dark as
// the system is), exactly as it appears between <style> and </style>, so a
// Content-Security-Policy can allow it by hash (upstream OAUTH_PAGE_STYLE,
// pi v1.11.0 cd55b232b).
const OAuthPageStyle = `
    :root {
      --text: #18181b;
      --text-dim: #52525b;
      --page-bg: #fafafa;
      --font-sans: ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "Helvetica Neue", Arial, "Noto Sans", sans-serif, "Apple Color Emoji", "Segoe UI Emoji", "Segoe UI Symbol", "Noto Color Emoji";
      --font-mono: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", "Courier New", monospace;
    }
    @media (prefers-color-scheme: dark) {
      :root {
        --text: #fafafa;
        --text-dim: #a1a1aa;
        --page-bg: #09090b;
      }
    }
    * { box-sizing: border-box; }
    html { color-scheme: light dark; }
    body {
      margin: 0;
      min-height: 100vh;
      display: flex;
      align-items: center;
      justify-content: center;
      padding: 24px;
      background: var(--page-bg);
      color: var(--text);
      font-family: var(--font-sans);
      text-align: center;
    }
    main {
      width: 100%;
      max-width: 560px;
      display: flex;
      flex-direction: column;
      align-items: center;
      justify-content: center;
    }
    .logo {
      width: 72px;
      height: 72px;
      display: block;
      margin-bottom: 24px;
    }
    h1 {
      margin: 0 0 10px;
      font-size: 28px;
      line-height: 1.15;
      font-weight: 650;
      color: var(--text);
    }
    p {
      margin: 0;
      line-height: 1.7;
      color: var(--text-dim);
      font-size: 15px;
    }
    .details {
      margin-top: 16px;
      font-family: var(--font-mono);
      font-size: 13px;
      color: var(--text-dim);
      white-space: pre-wrap;
      word-break: break-word;
    }
  `

// OAuthPageOptions are the texts of an OAuth landing page; all are escaped.
type OAuthPageOptions struct {
	Title   string
	Heading string
	Message string
	// Details is shown below the message in a monospace font.
	Details string
}

// OAuthPageHTML renders the OAuth landing page with Pi's logo and the given
// texts (upstream oauthPageHtml, pi v1.11.0 cd55b232b).
func OAuthPageHTML(options OAuthPageOptions) string {
	title := escapeOAuthHTML(options.Title)
	heading := escapeOAuthHTML(options.Heading)
	message := escapeOAuthHTML(options.Message)
	details := ""
	if options.Details != "" {
		details = `<div class="details">` + escapeOAuthHTML(options.Details) + `</div>`
	}
	return `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <meta name="color-scheme" content="light dark" />
  <title>` + title + `</title>
  <style>` + OAuthPageStyle + `</style>
</head>
<body>
  <main>
    <div class="logo">` + oauthLogoSVG + `</div>
    <h1>` + heading + `</h1>
    <p>` + message + `</p>
    ` + details + `
  </main>
</body>
</html>`
}

// OAuthSuccessHTML renders the success page (upstream oauthSuccessHtml).
func OAuthSuccessHTML(message string) string {
	return OAuthPageHTML(OAuthPageOptions{
		Title:   "Authentication successful",
		Heading: "Authentication successful",
		Message: message,
	})
}

// OAuthErrorHTML renders the failure page (upstream oauthErrorHtml).
func OAuthErrorHTML(message, details string) string {
	return OAuthPageHTML(OAuthPageOptions{
		Title:   "Authentication failed",
		Heading: "Authentication failed",
		Message: message,
		Details: details,
	})
}

var oauthHTMLEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;", "'", "&#39;")

func escapeOAuthHTML(value string) string { return oauthHTMLEscaper.Replace(value) }

// randomValue returns 32 random bytes as unpadded base64url, matching
// randomBytes(32).toString("base64url") (upstream randomValue, the ChatGPT
// flow's state and nonce).
func randomValue() (string, error) {
	buffer := make([]byte, 32)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

// randomHex returns n random bytes as a hex string (upstream createState).
func randomHex(n int) (string, error) {
	bytes := make([]byte, n)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}
