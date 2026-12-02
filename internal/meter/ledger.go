package meter

import (
	"bufio"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"time"
)

// maxLedgerLineBytes bounds the largest single ledger line ReadLedgerAll will
// scan; it matches internal/sandbox's own bound on a relay log line.
const maxLedgerLineBytes = 4 * 1024 * 1024

// LedgerRecord is one per-event line of the usage ledger: the tokens and cost
// of ONE response (not a cumulative total), the reasoning effort that request
// asked for, and the raw cache-hit count behind the weighted input figure.
// Append writes every field and ReadLedgerAll reads every field back.
type LedgerRecord struct {
	TS                string `json:"ts"`
	InputTokens       int64  `json:"input_tokens"`
	OutputTokens      int64  `json:"output_tokens"`
	CostMicroUSD      int64  `json:"cost_micro_usd"`
	ReasoningEffort   string `json:"reasoning_effort,omitempty"`
	CachedInputTokens int64  `json:"cached_input_tokens,omitempty"`
	// UncachedInputTokens is the raw count of this response's input tokens
	// that were neither cache hits nor cache writes, unweighted: the figure
	// an audit of fresh input wants. InputTokens is not it (see Append).
	UncachedInputTokens int64 `json:"uncached_input_tokens,omitempty"`
	// Kind is "" for a usage record (every field above, exactly the line
	// shape the relay has always written) or one of the event kinds below,
	// which carry RequestID and the estimate fields instead of usage. A line
	// with a Kind is never a usage record.
	Kind string `json:"kind,omitempty"`
	// RequestID links an admit record to its complete record.
	RequestID string `json:"request_id,omitempty"`
	// EstimateTokens/EstimateOutputTokens/EstimateCostMicroUSD are the
	// worst-case estimate an admit record reserved: EstimateTokens is the
	// input plus output tokens, EstimateOutputTokens the output part.
	EstimateTokens       int64 `json:"estimate_tokens,omitempty"`
	EstimateOutputTokens int64 `json:"estimate_output_tokens,omitempty"`
	EstimateCostMicroUSD int64 `json:"estimate_cost_micro_usd,omitempty"`
	// Settled, on a complete record, is how the request ended: one of the
	// Settled* values. Empty on a record written before the field existed.
	Settled string `json:"settled,omitempty"`
	// Status, on a complete record, is the upstream's HTTP status, 0 when
	// no response head reached the meter (the request was never answered).
	Status int `json:"status,omitempty"`
	// RetryAfterSeconds, on a complete record of a response that was not a
	// success, is its Retry-After header as seconds from when it arrived, 0
	// when it sent none or one the meter could not read.
	RetryAfterSeconds int64 `json:"retry_after_seconds,omitempty"`
	// Failed, on a complete record, is set when a 200 event stream's
	// terminal event reported a failure (response.failed), whatever it
	// settled as. Absent means false.
	Failed bool `json:"failed,omitempty"`
	// EstimateCause and the fields after it, on a complete record settled
	// "estimate", say why usage could not be read: one of the Cause*
	// values, the request path and response content type, the terminal
	// event's name when one arrived, the distinct event names seen (at most
	// 20) and a short error text. Names and sizes only, never response or
	// prompt content. Absent on any other record.
	EstimateCause    string   `json:"estimate_cause,omitempty"`
	CausePath        string   `json:"path,omitempty"`
	CauseContentType string   `json:"content_type,omitempty"`
	TerminalEvent    string   `json:"terminal_event,omitempty"`
	EventsSeen       []string `json:"events_seen,omitempty"`
	CauseError       string   `json:"error_text,omitempty"`
}

// How a complete record's request ended.
const (
	// SettledExact: the response's own usage was read and charged.
	SettledExact = "exact"
	// SettledEstimate: the reserved estimate was charged (usage could not
	// be read, or no response ever arrived and the reservation expired).
	SettledEstimate = "estimate"
	// SettledReleased: nothing was charged (the response was not a success, or a 200
	// stream failed before any work).
	SettledReleased = "released"
)

// Ledger event kinds written by the meter service next to usage records.
const (
	// LedgerKindAdmit: a request was admitted and its estimate reserved.
	LedgerKindAdmit = "admit"
	// LedgerKindComplete: an admitted request settled (exact usage, estimate
	// or release); its usage is in a preceding usage record, if any.
	LedgerKindComplete = "complete"
	// LedgerKindCeilingExceeded: a request was refused at a ceiling.
	LedgerKindCeilingExceeded = "ceiling_exceeded"
	// LedgerKindBudgetExceeded: a request was refused at a window budget.
	LedgerKindBudgetExceeded = "budget_exceeded"
	// LedgerKindRateLimited: a request was refused at the request rate.
	LedgerKindRateLimited = "rate_limited"
)

// Ledger is the usage ledger file, opened for append.
type Ledger struct {
	file   *os.File
	logger *log.Logger
}

// OpenLedger opens path for append, creating it when absent. The error text
// is the relay's start-up refusal: a caller that set a ledger path has
// already committed to needing this evidence, so failing to open it must stop
// the process rather than fall back to log-only accounting.
func OpenLedger(path string, logger *log.Logger) (*Ledger, error) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open usage ledger %s: %w (this relay's spend evidence cannot be durably recorded)", path, err)
	}
	return &Ledger{file: f, logger: logger}, nil
}

// Close closes the ledger file.
func (l *Ledger) Close() error {
	return l.file.Close()
}

// Append durably records ONE accounting event's own input/output tokens and
// cost -- not the cumulative totals the "usage: " log line carries -- as a
// single JSON line appended to the ledger file and fsync'd before returning.
// A no-op on a nil Ledger (no ledger path was configured).
// rec.ReasoningEffort is THIS event's own requested reasoning effort (the
// ledger is a per-event record, unlike the "usage: " log line's running
// highest), added as a "reasoning_effort" field when non-empty, omitted
// entirely otherwise, so internal/sandbox's readUsageLedger can distinguish
// "never seen" from a value it must still re-validate before trusting.
// rec.InputTokens is already weighted (Account.AddUsage's weightedMeterInput,
// see cachedInputWeightPercent) -- the same figure the token window/ceiling
// and the cumulative input total use, so the fallback path sums to the same
// consumed-token figure a confirmed docker-logs read would have reported.
// rec.CachedInputTokens (the raw, unweighted cache-hit count this event's own
// parser reported, clamped to [0, meterInputTokens] by WeightedInputTokens) is
// recorded additively as "cached_input_tokens" when > 0, omitted entirely
// otherwise (2026-09-28 operator decision) -- so an audit reading this ledger
// can see both the weighted figure that counted against budgets and the raw
// split behind it, without this relay needing to keep a second, unweighted
// ledger. rec.UncachedInputTokens (the raw uncached input count the cost
// is priced from) is recorded as "uncached_input_tokens" when > 0, so an
// audit never has to back it out of the weighted input_tokens. Like
// cached_input_tokens it is absent both when the count is 0 and on a line
// written before the field existed, and on a response whose usage could not
// be read it carries the conservative estimate, as input_tokens does (the
// request's complete record says settled "estimate"). rec.TS defaults to the current UTC time.
//
// This exists for exactly the case the "usage: " log line cannot cover: that
// line lives only in the meter's own stdout. The ledger file is on a host
// directory the meter's container binds read-write, so the write survives
// however this process ends, and factoryd reads each sandbox's spend from it
// (sandbox.SandboxMeterUsage), never from the log.
//
// One JSON line per call, appended (not rewritten) and fsync'd individually: a
// crash mid-write can only ever corrupt or truncate the LAST line, never an
// earlier one, since each call's write+fsync completes before the next one
// starts (both only ever run while the relay's budgetMu is held). A write or
// fsync failure is logged and otherwise ignored -- this is a durability
// backstop for the crash case, not the primary accounting record, so it must
// never make an otherwise-successful request fail.
func (l *Ledger) Append(rec LedgerRecord) {
	if l == nil {
		return
	}
	ts := rec.TS
	if ts == "" {
		ts = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if rec.Kind != "" {
		l.appendLine(eventLine(ts, rec))
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "{\"ts\":%q,\"input_tokens\":%d,\"output_tokens\":%d,\"cost_micro_usd\":%d",
		ts, rec.InputTokens, rec.OutputTokens, rec.CostMicroUSD)
	if rec.ReasoningEffort != "" {
		fmt.Fprintf(&b, ",\"reasoning_effort\":%q", rec.ReasoningEffort)
	}
	if rec.CachedInputTokens > 0 {
		fmt.Fprintf(&b, ",\"cached_input_tokens\":%d", rec.CachedInputTokens)
	}
	if rec.UncachedInputTokens > 0 {
		fmt.Fprintf(&b, ",\"uncached_input_tokens\":%d", rec.UncachedInputTokens)
	}
	b.WriteString("}\n")
	l.appendLine(b.String())
}

// eventLine is the JSON line of a non-usage record: kind, request id and,
// when set, the estimate fields -- never input_tokens/output_tokens/
// cost_micro_usd.
func eventLine(ts string, rec LedgerRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "{\"ts\":%q,\"kind\":%q", ts, rec.Kind)
	if rec.RequestID != "" {
		fmt.Fprintf(&b, ",\"request_id\":%q", rec.RequestID)
	}
	if rec.EstimateTokens > 0 {
		fmt.Fprintf(&b, ",\"estimate_tokens\":%d", rec.EstimateTokens)
	}
	if rec.EstimateOutputTokens > 0 {
		fmt.Fprintf(&b, ",\"estimate_output_tokens\":%d", rec.EstimateOutputTokens)
	}
	if rec.EstimateCostMicroUSD > 0 {
		fmt.Fprintf(&b, ",\"estimate_cost_micro_usd\":%d", rec.EstimateCostMicroUSD)
	}
	if rec.Settled != "" {
		fmt.Fprintf(&b, ",\"settled\":%q", rec.Settled)
	}
	if rec.Status > 0 {
		fmt.Fprintf(&b, ",\"status\":%d", rec.Status)
	}
	if rec.RetryAfterSeconds > 0 {
		fmt.Fprintf(&b, ",\"retry_after_seconds\":%d", rec.RetryAfterSeconds)
	}
	if rec.Failed {
		b.WriteString(",\"failed\":true")
	}
	if rec.EstimateCause != "" {
		fmt.Fprintf(&b, ",\"estimate_cause\":%q", rec.EstimateCause)
		for _, f := range []struct{ key, value string }{{"path", rec.CausePath}, {"content_type", rec.CauseContentType}, {"terminal_event", rec.TerminalEvent}, {"error_text", rec.CauseError}} {
			if f.value != "" {
				fmt.Fprintf(&b, ",\"%s\":%q", f.key, f.value)
			}
		}
		if len(rec.EventsSeen) > 0 {
			events, _ := json.Marshal(rec.EventsSeen)
			fmt.Fprintf(&b, ",\"events_seen\":%s", events)
		}
	}
	b.WriteString("}\n")
	return b.String()
}

// appendLine writes one finished line and fsyncs it; a failure is logged.
func (l *Ledger) appendLine(line string) {
	if _, err := l.file.WriteString(line); err != nil {
		l.logger.Printf("usage ledger append failed: %v", err)
		return
	}
	if err := l.file.Sync(); err != nil {
		l.logger.Printf("usage ledger fsync failed: %v", err)
	}
}

// ReadLedgerAll returns every well-formed ledger line of path, in order:
// usage records and event records (admit, complete, and the three deny kinds), every
// field filled, which is what the meter service replays after a restart. A
// blank line, and a truncated or corrupt one -- the shape a crash mid-write
// leaves -- is skipped, never an error and never a stop: every other line was
// fsync'd before the next was appended, so it stays trustworthy. An error is
// returned only when the file cannot be opened (the returned slice is then
// nil) or the scan itself fails (the records read so far are returned with
// it).
func ReadLedgerAll(path string) ([]LedgerRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var records []LedgerRecord
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), maxLedgerLineBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var entry LedgerRecord
		if json.Unmarshal([]byte(line), &entry) == nil {
			records = append(records, entry)
		}
	}
	return records, scanner.Err()
}
