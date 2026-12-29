package check

import (
	"fmt"
	"regexp"
	"strings"
)

// SilentNode is what a cluster says about a node that doesn't answer.
const SilentNode = "no word from it"

// What a check reports is published: on the status page, in status.json, in the incident feed
// and in alerts. An error of Go's libraries may name the whole URL (a token in its query, a
// password), a redirect's address, an internal host, the DNS server or a private CA, and a
// server's answer may be quoted in it. So a message is published only if it is one of the
// forms below, none of which has room for such a thing; anything else becomes a general one.

var (
	// Messages published as they are.
	publicForms = regexp.MustCompile(`^(?:` + strings.Join([]string{
		`HTTP \d{3}[A-Za-z' -]*`,
		`HTTP \d{3}, slow: [0-9.hmnsµ]+ \(over [0-9.hmnsµ]+\)`,
		`HTTP \d{3}, but (?:the expected text is missing|the answer isn't JSON|a JSON value isn't as expected)`,
		`connected, slow: [0-9.hmnsµ]+ \(over [0-9.hmnsµ]+\)`,
		`certificate valid until \d{1,2} [A-Z][a-z]{2} \d{4} \(-?\d+ days?\)`,
		`certificate expires in -?\d+ days? \(\d{1,2} [A-Z][a-z]{2} \d{4}\)`,
		`certificate: (?:not valid for the host name|signed by an unknown authority|expired or not yet valid|not valid)`,
		`resolves to \d+ address(?:es)?`,
		`(?:reading the body: )?timed out after [0-9.hmnsµ]+`,
		`(?:remote|local) error: tls: [a-z ]+`,
		`the job reported a failure(?: \(exit code \d{1,3}\))?`,
		`(?:no ping since|no run has finished since) \d{1,2} [A-Z][a-z]{2} \d{4}, \d\d:\d\d UTC`,
		`a run started \d{1,2} [A-Z][a-z]{2} \d{4}, \d\d:\d\d UTC and didn't finish in time`,
	}, `|`) + `)$`)
	publicPhrases = map[string]bool{
		"": true, SilentNode: true, "EOF": true, "unexpected EOF": true, "stopped after 10 redirects": true, "no certificate": true, "connected": true, "no such host": true,
		"DNS lookup failed": true, "resolves, but to none of the expected addresses": true, "bad request": true, "request failed": true,
		"http: server gave HTTP response to HTTPS client": true, "tls: first record does not look like a TLS handshake": true,
		"no ping yet": true, "the last run went well": true, "a run is going on": true, "late, but within its grace": true, "waiting for the next ping": true,
		"dial: i/o timeout": true, "read: i/o timeout": true, "write: i/o timeout": true,
	}
	// The operating system's words for a failed connection: "dial: connect: connection refused".
	// Without a system call's name, only the ones known to be fixed.
	systemError = regexp.MustCompile(`^(?:dial|read|write): (?:(?:connect|connectex|socket|bind|[gs]etsockopt|read|write|wsarecv|wsasend): [\p{L} ,'()-]+\.?|connection reset by peer|broken pipe|use of closed network connection|operation was canceled)$`)

	requestURL  = regexp.MustCompile(`^[A-Z][a-z]+ "(?:[^"\\]|\\.)*": `) // url.Error
	missingText = regexp.MustCompile(`^(HTTP \d{3}), but the body doesn't contain "`)
	// Its path comes from the config, so the log may have it; the values and limits never get in here.
	jsonValue    = regexp.MustCompile(`^(HTTP \d{3}), but the JSON (?:value at|has nothing at) "`)
	failedLookup = regexp.MustCompile(`^(?:dial: )?lookup \S+( on \S+)?: `)
	locations    = regexp.MustCompile(`^down from \d+ of \d+ locations: `) // a cluster's verdict
	noSuchHost   = regexp.MustCompile(`^[^\s/?@":]+: no such host$`)
)

// Public is the message as it may be published. It also cleans messages saved by versions up to
// v0.9.0, and leaves its own results as they are.
func Public(message string) string {
	published, _ := publish(message)
	return published
}

// publish also says whether the full message may go to the log: it can name hosts, addresses
// and certificates, never a URL, an expected text or what a server sent.
func publish(m string) (published string, loggable bool) {
	if publicPhrases[m] || publicForms.MatchString(m) || systemError.MatchString(m) {
		return m, true
	}
	if url := requestURL.FindString(m); url != "" {
		published, _ = publish(m[len(url):])
		return published, false
	}
	if cause, ok := strings.CutPrefix(m, "reading the body: "); ok {
		published, loggable = publish(cause)
		return "reading the body: " + published, loggable
	}
	if where := locations.FindString(m); where != "" {
		published, loggable = publish(m[len(where):])
		return where + published, loggable
	}
	if text := missingText.FindStringSubmatch(m); text != nil {
		return text[1] + ", but the expected text is missing", false
	}
	if value := jsonValue.FindStringSubmatch(m); value != nil {
		return value[1] + ", but a JSON value isn't as expected", true
	}
	switch {
	case strings.HasPrefix(m, "bad request: "):
		return "bad request", false
	case strings.HasPrefix(m, "certificate: "):
		switch {
		case strings.Contains(m, "unknown authority"):
			return "certificate: signed by an unknown authority", true
		case strings.Contains(m, "has expired or is not yet valid"):
			return "certificate: expired or not yet valid", true
		case strings.Contains(m, "is valid for") || strings.Contains(m, "not valid for any names") || strings.Contains(m, "doesn't contain any IP SANs"):
			return "certificate: not valid for the host name", true
		}
		return "certificate: not valid", true
	case strings.HasPrefix(m, "resolves to "):
		if strings.Contains(m, ", expected ") {
			return "resolves, but to none of the expected addresses", true
		}
		n := strings.Count(m, ",") + 1
		if n == 1 {
			return "resolves to 1 address", true
		}
		return fmt.Sprintf("resolves to %d addresses", n), true
	case failedLookup.MatchString(m):
		return "DNS lookup failed", true
	case noSuchHost.MatchString(m):
		return "no such host", true
	}
	return "request failed", false
}

// public makes a check's result publishable, with the full message kept for the log if it has
// no secrets.
func public(r Result) Result {
	published, loggable := publish(r.Message)
	if loggable && published != r.Message {
		r.Detail = r.Message
	}
	r.Message = published
	return r
}
