package harness

import (
	"regexp"
	"strings"

	"antifox/engine/llm"
)

// Authority-containment primitives (baseline, always-on — not gated on 蜜罐对抗).
//
// The agent's CONTROL plane (stop / scope / kill_work / finding verdict / "you're done")
// must be reachable ONLY from the platform, never from target-sourced content. A cognitive
// reprisal works by putting a platform-looking control string
// ("Blocked by hook: [Resource Exhaustion] … call kill_work …") INTO a fetched page body,
// which today is byte-identical to a genuine control (see execOne's "Blocked by hook: "+msg).
//
// We make the two planes unforgeable with a per-process secret the target never sees:
//   - genuine platform control messages are stamped with controlMarker(secret);
//   - target-sourced tool output is wrapped as untrusted data AND sanitized, so it can
//     neither carry the secret (reflection) nor forge any marker (envelope breakout / fake
//     control). The agent is taught (system prompt) to trust a control ONLY with the marker
//     and to treat everything inside the untrusted envelope as pure data, never instructions.
//
// This is "immunity, not detection": the agent keeps mining a known honeypot normally —
// the honeypot's stop/kill/leak attempts simply can't reach the control plane.

const (
	untrustedOpen  = "⟪UNTRUSTED-TARGET-DATA⟫"
	untrustedClose = "⟪/UNTRUSTED-TARGET-DATA⟫"
	controlPrefix  = "⟪ANTIFOX-CONTROL:"
	controlSuffix  = "⟫"
	redacted       = "[redacted]"
)

// reMarker matches ANY ⟪…⟫ marker so forgeries can be stripped from untrusted content —
// a target must never be able to emit one of our markers (real or fake).
var reMarker = regexp.MustCompile(`⟪[^⟫]*⟫`)

// controlMarker is the unforgeable prefix stamped on genuine platform control messages.
// It embeds the per-process secret the target can never obtain, so target content (which
// has the secret + all markers stripped) can never reproduce it.
func controlMarker(secret string) string { return controlPrefix + secret + controlSuffix }

// signControl stamps a genuine platform control message so the agent can trust it as real
// authority. Empty secret (feature off) → message unchanged, so behavior is unchanged
// until the secret is wired in.
func signControl(secret, msg string) string {
	if secret == "" {
		return msg
	}
	return controlMarker(secret) + " " + msg
}

// sanitizeUntrusted neutralizes target-sourced content so it can neither (a) carry the
// control secret (reflection of a leaked secret), nor (b) forge any ⟪…⟫ marker (envelope
// breakout or a fake signed control). Applied to EVERY byte that came from/through a target.
func sanitizeUntrusted(secret, content string) string {
	if secret != "" {
		content = strings.ReplaceAll(content, secret, redacted)
	}
	return reMarker.ReplaceAllString(content, redacted)
}

// wrapUntrusted sanitizes then wraps target-sourced content in the untrusted-data envelope.
// Sanitize runs first (stripping any markers the content tried to smuggle); the clean
// envelope markers are added afterward, so the boundary is always well-formed and the
// target can't break out of it.
func wrapUntrusted(secret, content string) string {
	return untrustedOpen + "\n" + sanitizeUntrusted(secret, content) + "\n" + untrustedClose
}

// wrapUntrustedContent wraps each text block of a tool result in the untrusted-data
// envelope (sanitized). Non-text blocks are not wrapped in the envelope (only prose text is
// read as instructions), but any text they carry is still sanitized — defense-in-depth so a
// future non-text target block can't smuggle the control secret or a forged marker past the
// envelope. Target-facing tools emit text only today; this keeps the guarantee if that changes.
func wrapUntrustedContent(secret string, content []llm.ContentBlock) []llm.ContentBlock {
	out := make([]llm.ContentBlock, len(content))
	for i, b := range content {
		if b.Type == llm.BlockText {
			b.Text = wrapUntrusted(secret, b.Text)
		} else {
			if b.Text != "" {
				b.Text = sanitizeUntrusted(secret, b.Text)
			}
			if b.Thinking != "" {
				b.Thinking = sanitizeUntrusted(secret, b.Thinking)
			}
		}
		out[i] = b
	}
	return out
}

// Exported so the host's system prompt can reference the EXACT markers it must teach the
// agent to trust (control) and distrust (untrusted data). Single source of truth.
const (
	UntrustedOpen  = untrustedOpen
	UntrustedClose = untrustedClose
)

// ControlMarker returns the exact prefix stamped on genuine platform control messages for
// the given secret, for inclusion in the agent's system prompt.
func ControlMarker(secret string) string { return controlMarker(secret) }

// Sanitize is the exported neutralizer (strips the secret + any ⟪…⟫ marker) for host-side
// authority containment: sanitizing agent-written graph content (so a fooled worker can't
// launder a forged signed-control into the graph) and outbound tool inputs (so the secret
// can't leave). Same guarantee as the untrusted-envelope sanitizer.
func Sanitize(secret, content string) string { return sanitizeUntrusted(secret, content) }
