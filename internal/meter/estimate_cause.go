package meter

import (
	"bytes"
	"fmt"
	"strings"
)

// Why a request settled at its estimate, recorded on the ledger's complete
// record and in the "usage unmeterable" log line. Observability only: the
// cause never changes what is charged.
const (
	// CauseNoTerminalEvent: an event stream ended without its terminal event.
	CauseNoTerminalEvent = "no_terminal_event"
	// CauseTerminalWithoutUsage: the terminal event arrived but carried no
	// usable usage.
	CauseTerminalWithoutUsage = "terminal_without_usage"
	// CauseUnparsedJSONBody: a non-stream body whose usage could not be read.
	CauseUnparsedJSONBody = "unparsed_json_body"
	// CauseEventTooLarge: one event, or one buffered body, exceeded its bound.
	CauseEventTooLarge = "event_too_large"
	// CauseReadError: the response never reached its end (the session ended
	// first) and no usage had been read.
	CauseReadError = "read_error"
	// CauseOther: anything else, including a reservation that expired with
	// no response, or a policy that could not be read.
	CauseOther = "other"
)

const (
	maxEventsSeen    = 20
	maxEventNameLen  = 48
	maxCauseErrBytes = 200
	maxContentType   = 100
	maxCausePath     = 200
	maxTapLineBytes  = 256
)

// estimateCause is the evidence behind one estimate settlement. It holds
// names and sizes only, never response or prompt bytes.
type estimateCause struct {
	cause         string
	path          string
	contentType   string
	terminalEvent string
	eventsSeen    []string
	errText       string
}

// eventTap reads an event stream's line structure, in parallel with its
// usage parser, to name the events it carried. It keeps only each line's
// first maxTapLineBytes bytes.
type eventTap struct {
	partial  []byte
	skipLine bool
	seen     []string
	terminal string
}

// terminalEvents are the event names (or the [DONE] sentinel) that end a
// stream of any supported format.
var terminalEvents = map[string]bool{
	"response.completed":  true,
	"response.incomplete": true,
	"response.failed":     true,
	"message_stop":        true,
	"[DONE]":              true,
}

func (t *eventTap) Write(p []byte) {
	for len(p) > 0 {
		newline := bytes.IndexByte(p, '\n')
		chunk := p
		if newline >= 0 {
			chunk = p[:newline]
		}
		if room := maxTapLineBytes - len(t.partial); room > 0 {
			t.partial = append(t.partial, chunk[:min(len(chunk), room)]...)
		}
		if newline < 0 {
			return
		}
		t.line(strings.TrimSuffix(string(t.partial), "\r"))
		t.partial = t.partial[:0]
		p = p[newline+1:]
	}
}

// line names the event a data: or event: line carries.
func (t *eventTap) line(line string) {
	switch {
	case strings.HasPrefix(line, "event:"):
		t.name(strings.TrimSpace(strings.TrimPrefix(line, "event:")))
	case strings.HasPrefix(line, "data:"):
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			t.name(data)
		} else if rest, ok := strings.CutPrefix(data, `{"type":"`); ok {
			name, _, _ := strings.Cut(rest, `"`)
			t.name(name)
		}
	}
}

func (t *eventTap) name(raw string) {
	name := sanitizeCauseText(raw, maxEventNameLen)
	if name == "" {
		return
	}
	if terminalEvents[name] && t.terminal == "" {
		t.terminal = name
	}
	for _, seen := range t.seen {
		if seen == name {
			return
		}
	}
	if len(t.seen) < maxEventsSeen {
		t.seen = append(t.seen, name)
	}
}

// sanitizeCauseText keeps printable ASCII only and at most limit bytes.
func sanitizeCauseText(s string, limit int) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= limit {
			break
		}
		if r >= 0x20 && r < 0x7f {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// String is the log line's suffix.
func (c estimateCause) String() string {
	return fmt.Sprintf("cause=%s path=%q content_type=%q terminal_event=%q events_seen=%v error=%q",
		c.cause, c.path, c.contentType, c.terminalEvent, c.eventsSeen, c.errText)
}
