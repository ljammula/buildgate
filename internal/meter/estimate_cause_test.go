package meter

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestEstimateSettlementRecordsItsCause(t *testing.T) {
	event := func(typ string) string { return "data: {\"type\":\"" + typ + "\"}\n\n" }
	secret := "SECRET-PROMPT-TEXT"
	huge := "data: {\"type\":\"response.output_text.delta\",\"delta\":\"" + strings.Repeat("a", MaxSSEEventBytes+10) + "\"}\n\n"
	cases := []struct {
		name       string
		resp       httpResponse
		wantCause  string
		wantTerm   string
		wantEvents []string
	}{
		{"stream ends without a terminal event",
			httpResponse{contentType: "text/event-stream", chunks: [][]byte{[]byte(event("response.created") + event("response.output_text.delta"))}},
			CauseNoTerminalEvent, "", []string{"response.created", "response.output_text.delta"}},
		{"terminal event without usage",
			httpResponse{contentType: "text/event-stream", chunks: [][]byte{[]byte(event("response.created") + "data: {\"type\":\"response.completed\",\"response\":{\"usage\":null,\"x\":\"" + secret + "\"}}\n\n")}},
			CauseTerminalWithoutUsage, "response.completed", []string{"response.created", "response.completed"}},
		{"non-stream body without usage",
			httpResponse{contentType: "application/json", chunks: [][]byte{[]byte(`{"output":[],"x":"` + secret + `"}`)}},
			CauseUnparsedJSONBody, "", nil},
		{"event over the bound",
			httpResponse{contentType: "text/event-stream", chunks: [][]byte{[]byte(event("response.created")), []byte(huge)}},
			CauseEventTooLarge, "", []string{"response.created", "response.output_text.delta"}},
		{"session ends before the body does",
			httpResponse{contentType: "text/event-stream", chunks: [][]byte{[]byte(event("response.output_text.delta"))}, noFinal: true, sessionEnd: true},
			CauseReadError, "", []string{"response.output_text.delta"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			config := policyStruct(t, map[string]any{"usage_format": "openai-responses", "request_format": "openai-responses"})
			f.evaluate(config, httpRequest{sandboxID: "sbx-1", requestID: "r1", body: []byte(`{"input":[]}`)})
			tc.resp.sandboxID, tc.resp.requestID, tc.resp.path = "sbx-1", "r1", "/responses/compact?x=1"
			f.respond(config, tc.resp)
			// What is charged is the estimate, exactly as before.
			if in, out, _ := f.usage("sbx-1"); in != 12 || out != 4096 {
				t.Fatalf("usage = %d+%d, want the estimate 12+4096", in, out)
			}
			rec := completeRecord(t, filepath.Join(f.root, "run-1", "sbx-1.jsonl"))
			if rec.Settled != SettledEstimate || rec.EstimateCause != tc.wantCause {
				t.Fatalf("settled %q cause %q, want estimate %q", rec.Settled, rec.EstimateCause, tc.wantCause)
			}
			if rec.CausePath != "/responses/compact?x=1" || rec.CauseContentType != tc.resp.contentType {
				t.Fatalf("path %q content type %q", rec.CausePath, rec.CauseContentType)
			}
			if rec.TerminalEvent != tc.wantTerm || !reflect.DeepEqual(rec.EventsSeen, tc.wantEvents) {
				t.Fatalf("terminal %q events %v, want %q %v", rec.TerminalEvent, rec.EventsSeen, tc.wantTerm, tc.wantEvents)
			}
			if len(rec.CauseError) > maxCauseErrBytes {
				t.Fatalf("error text is %d bytes", len(rec.CauseError))
			}
			raw := rec.CauseError + strings.Join(rec.EventsSeen, "")
			if strings.Contains(raw, secret) {
				t.Fatalf("record carries response content: %+v", rec)
			}
		})
	}
}

func TestExpiredReservationRecordsOtherCause(t *testing.T) {
	f := newFixture(t)
	config := policyStruct(t, map[string]any{"usage_format": "openai-responses", "request_format": "openai-responses"})
	f.evaluate(config, httpRequest{sandboxID: "sbx-1", requestID: "r1", body: []byte(`{"input":[]}`)})
	f.clock.Advance(2 * 60 * 1e9)
	if n := f.registry.Reap(); n != 1 {
		t.Fatalf("reaped %d", n)
	}
	if in, out, _ := f.usage("sbx-1"); in != 12 || out != 4096 {
		t.Fatalf("usage = %d+%d, want 12+4096", in, out)
	}
	rec := completeRecord(t, filepath.Join(f.root, "run-1", "sbx-1.jsonl"))
	if rec.Settled != SettledEstimate || rec.EstimateCause != CauseOther {
		t.Fatalf("record = %+v", rec)
	}
}

func TestEventTapCapsAndSanitizesNames(t *testing.T) {
	tap := &eventTap{}
	for i := 0; i < 30; i++ {
		tap.Write([]byte("event: e" + strings.Repeat("x", i) + "\n"))
	}
	tap.Write([]byte("event: bad\x01name\xff" + strings.Repeat("y", 100) + "\n"))
	if len(tap.seen) != maxEventsSeen {
		t.Fatalf("saw %d names, want cap %d", len(tap.seen), maxEventsSeen)
	}
	for _, name := range tap.seen {
		if len(name) > maxEventNameLen {
			t.Fatalf("name %q too long", name)
		}
	}
}

func completeRecord(t *testing.T, path string) LedgerRecord {
	t.Helper()
	records, err := ReadLedgerAll(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if r.Kind == LedgerKindComplete {
			return r
		}
	}
	t.Fatalf("no complete record in %+v", records)
	return LedgerRecord{}
}
