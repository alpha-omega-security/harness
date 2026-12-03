package harness

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestClaudeParseStream(t *testing.T) {
	t.Parallel()

	input := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"session-1"}`,
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"hmm"},{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}},{"type":"text","text":"done"}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"ignored"}]}}`,
		`{"type":"future_event","payload":{"value":1}}`,
		`{"type":"result","result":"ok","total_cost_usd":0.42,"num_turns":2,"usage":{"input_tokens":10,"output_tokens":6}}`,
	}, "\n")

	var events []Event
	ClaudeHarness{}.ParseStream(strings.NewReader(input), func(event Event) {
		events = append(events, event)
	})
	if len(events) != 6 {
		t.Fatalf("got %d events: %+v", len(events), events)
	}
	if events[0].Kind != KindSession || events[0].SessionID != "session-1" {
		t.Errorf("session event = %+v", events[0])
	}
	if events[1].Kind != KindThinking || events[1].Text != "hmm" {
		t.Errorf("thinking event = %+v", events[1])
	}
	if events[2].Kind != KindTool || events[2].Text != "go test ./..." {
		t.Errorf("tool event = %+v", events[2])
	}
	if events[3].Kind != KindText || events[3].Text != "done" {
		t.Errorf("text event = %+v", events[3])
	}
	if events[4].Kind != KindText || !strings.Contains(events[4].Text, "future_event") {
		t.Errorf("unknown event = %+v", events[4])
	}
	if events[5].Kind != KindResult || events[5].Turns != 2 || events[5].CostUSD != 0.42 {
		t.Errorf("result event = %+v", events[5])
	}
}

func TestRateLimitInfo(t *testing.T) {
	t.Parallel()

	limit := &RateLimitInfo{
		Status:         "allowed",
		OverageStatus:  "rejected",
		IsUsingOverage: true,
		ResetsAt:       1_782_990_000,
		Type:           "five_hour",
	}
	if !limit.Rejected() {
		t.Fatal("Rejected() = false")
	}
	want := time.Unix(limit.ResetsAt, 0).UTC()
	if got := limit.ResetTime(); got == nil || !got.Equal(want) {
		t.Errorf("ResetTime() = %v, want %v", got, want)
	}
	if got := FormatEvent(Event{Kind: KindRateLimit, RateLimit: limit}); !strings.Contains(got, "five_hour") {
		t.Errorf("FormatEvent() = %q", got)
	}
}

func TestFormatEgressEvent(t *testing.T) {
	t.Parallel()

	if got := FormatEvent(Event{Kind: KindEgress, Text: "proxy denied blocked.test"}); got != "[egress] proxy denied blocked.test" {
		t.Errorf("FormatEvent() = %q", got)
	}
}

func TestCostFromUsage(t *testing.T) {
	t.Parallel()

	usage := Usage{
		InputTokens:      1_000_000,
		OutputTokens:     1_000_000,
		CacheReadTokens:  200_000,
		CacheWriteTokens: 100_000,
	}
	if got, want := CostFromUsage("anthropic/claude-sonnet-4-6[1m]", usage), 17.535; got != want {
		t.Errorf("CostFromUsage() = %v, want %v", got, want)
	}
	if got := CostFromUsage("unknown", usage); got != 0 {
		t.Errorf("unknown model cost = %v", got)
	}
	if got, want := CostFromUsage("claude-fable-5-1[1m]", usage), 58.3; got != want {
		t.Errorf("CostFromUsage(fable 5.1) = %v, want %v", got, want)
	}
	if got, want := CostFromUsage("claude-fable-5[1m]", usage), 58.45; got != want {
		t.Errorf("CostFromUsage(fable 5) = %v, want %v", got, want)
	}
}

func claudeEvents(input string) []Event {
	var events []Event
	ClaudeHarness{}.ParseStream(strings.NewReader(input), func(event Event) {
		events = append(events, event)
	})
	return events
}

func TestClaudeArgsIncludePartialMessages(t *testing.T) {
	t.Parallel()

	args := ClaudeHarness{}.Args(Job{Prompt: "go"})
	if i := slices.Index(args, "--verbose"); i < 0 || args[i+1] != "--include-partial-messages" {
		t.Errorf("Args() = %v, want --include-partial-messages after --verbose", args)
	}
}

func TestClaudeUsageEvents(t *testing.T) {
	t.Parallel()

	const model = "claude-haiku-4-5-20251001"
	usage := `"usage":{"input_tokens":10,"cache_creation_input_tokens":4570,"cache_read_input_tokens":16626,"output_tokens":3}`
	input := strings.Join([]string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_X","model":"` + model + `",` + usage + `}},"api_message_id":"msg_X"}`,
		`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}},"api_message_id":"msg_X"}`,
		`{"type":"assistant","message":{"id":"msg_X","model":"` + model + `","content":[{"type":"text","text":"hi"}],` + usage + `}}`,
		`{"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}},"api_message_id":"msg_X"}`,
		`{"type":"stream_event","event":{"type":"content_block_stop","index":0},"api_message_id":"msg_X"}`,
		`{"type":"assistant","message":{"id":"msg_X","model":"` + model + `","content":[{"type":"tool_use","name":"Bash","input":{"command":"ls"}}],` + usage + `}}`,
		`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"input_tokens":10,"cache_creation_input_tokens":4570,"cache_read_input_tokens":16626,"output_tokens":202}},"api_message_id":"msg_X"}`,
		`{"type":"stream_event","event":{"type":"message_stop"},"api_message_id":"msg_X"}`,
		`{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"id":"msg_sub","model":"` + model + `","content":[{"type":"text","text":"sub"}],"usage":{"input_tokens":2,"output_tokens":7}}}`,
		`{"type":"assistant","message":{"id":"msg_syn","model":"<synthetic>","content":[{"type":"text","text":"none"}],"usage":{"input_tokens":0,"output_tokens":0}}}`,
		`{"type":"assistant","message":{"id":"msg_unk","model":"mystery-model","content":[],"usage":{"input_tokens":1,"output_tokens":1}}}`,
		`{"type":"result","result":"ok","total_cost_usd":0.1,"num_turns":1,"usage":{"input_tokens":12,"output_tokens":210}}`,
	}, "\n")

	events := claudeEvents(input)
	var kinds []string
	var usageEvents []Event
	for _, event := range events {
		kinds = append(kinds, event.Kind)
		if event.Kind == KindUsage {
			usageEvents = append(usageEvents, event)
		}
	}
	// Delta lines and the zero-usage synthetic message emit no usage event
	// while the repeated assistant usage is reported once.
	wantKinds := []string{KindUsage, KindText, KindTool, KindUsage, KindText, KindUsage, KindText, KindUsage, KindResult}
	if !slices.Equal(kinds, wantKinds) {
		t.Fatalf("kinds = %v, want %v", kinds, wantKinds)
	}
	var main Usage
	for _, event := range usageEvents[:2] {
		main.InputTokens += event.Usage.InputTokens
		main.OutputTokens += event.Usage.OutputTokens
		main.CacheReadTokens += event.Usage.CacheReadTokens
		main.CacheWriteTokens += event.Usage.CacheWriteTokens
	}
	want := Usage{InputTokens: 10, OutputTokens: 202, CacheReadTokens: 16626, CacheWriteTokens: 4570}
	if main != want {
		t.Errorf("summed usage = %+v, want %+v", main, want)
	}
	first := usageEvents[0]
	if first.Model != model || first.Usage != (Usage{InputTokens: 10, OutputTokens: 3, CacheReadTokens: 16626, CacheWriteTokens: 4570}) {
		t.Errorf("message_start usage = %+v", first)
	}
	// Cache tokens are priced on top of input_tokens, per million tokens.
	if wantCost := (10*1.0 + 16626*0.1 + 4570*1.25 + 3*5.0) / 1e6; math.Abs(first.CostUSD-wantCost) > 1e-9 {
		t.Errorf("cost = %v, want %v", first.CostUSD, wantCost)
	}
	if delta := usageEvents[1]; delta.Model != model || delta.Usage != (Usage{OutputTokens: 199}) {
		t.Errorf("message_delta usage = %+v", delta)
	}
	if sub := usageEvents[2]; sub.Model != model || sub.Usage != (Usage{InputTokens: 2, OutputTokens: 7}) || sub.CostUSD <= 0 {
		t.Errorf("subagent usage = %+v", sub)
	}
	if unknown := usageEvents[3]; unknown.Model != "mystery-model" || unknown.CostUSD != 0 || unknown.Usage.InputTokens != 1 {
		t.Errorf("unknown model usage = %+v", unknown)
	}
	if result := events[len(events)-1]; result.Kind != KindResult || result.CostUSD != 0.1 || result.Usage.OutputTokens != 210 {
		t.Errorf("result = %+v", result)
	}
}

func TestClaudeUsageEventsLongPromptRate(t *testing.T) {
	t.Parallel()

	const model = "claude-haiku-5-5"
	input := strings.Join([]string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_long","model":"` + model + `","usage":{"input_tokens":10,"cache_creation_input_tokens":5000,"cache_read_input_tokens":120000,"output_tokens":3}}},"api_message_id":"msg_long"}`,
		`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":10,"cache_creation_input_tokens":5000,"cache_read_input_tokens":120000,"output_tokens":203}},"api_message_id":"msg_long"}`,
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_short","model":"` + model + `","usage":{"input_tokens":10,"cache_read_input_tokens":90000,"output_tokens":3}}},"api_message_id":"msg_short"}`,
	}, "\n")

	var costs []float64
	for _, event := range claudeEvents(input) {
		if event.Kind == KindUsage {
			costs = append(costs, event.CostUSD)
		}
	}
	// The second event holds only output growth and still takes the rate of
	// its 125,010-token prompt.
	want := []float64{
		(10*0.50 + 120000*0.05 + 5000*0.625 + 3*2.50) / 1e6,
		200 * 2.50 / 1e6,
		(10*0.10 + 90000*0.01 + 3*0.50) / 1e6,
	}
	if len(costs) != len(want) {
		t.Fatalf("usage costs = %v, want %v", costs, want)
	}
	for i := range want {
		if math.Abs(costs[i]-want[i]) > 1e-12 {
			t.Errorf("usage event %d cost = %v, want %v", i, costs[i], want[i])
		}
	}
}

func TestClaudeUsageEventsWithoutAPIMessageID(t *testing.T) {
	t.Parallel()

	// Older producers and plugin-rewritten events omit api_message_id, so the
	// delta must be attributed to the message the last message_start opened.
	const model = "claude-haiku-4-5-20251001"
	input := strings.Join([]string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_A","model":"` + model + `","usage":{"input_tokens":10,"output_tokens":3}}}}`,
		`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"input_tokens":10,"output_tokens":273}}}`,
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_B","model":"` + model + `","usage":{"input_tokens":20,"output_tokens":1}}}}`,
		`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":20,"output_tokens":40}}}`,
	}, "\n")

	var got []Usage
	for _, event := range claudeEvents(input) {
		if event.Kind == KindUsage {
			if event.Model != model {
				t.Errorf("usage event model = %q, want %q", event.Model, model)
			}
			got = append(got, event.Usage)
		}
	}
	want := []Usage{
		{InputTokens: 10, OutputTokens: 3},
		{OutputTokens: 270},
		{InputTokens: 20, OutputTokens: 1},
		{OutputTokens: 39},
	}
	if !slices.Equal(got, want) {
		t.Errorf("usage events = %+v, want %+v", got, want)
	}
}

func TestFormatUsageEvent(t *testing.T) {
	t.Parallel()

	usage := Usage{InputTokens: 10, OutputTokens: 202, CacheReadTokens: 16626, CacheWriteTokens: 4570}
	got := FormatEvent(Event{Kind: KindUsage, Model: "claude-haiku-4-5", Usage: usage, CostUSD: 0.0123})
	if want := "[usage] claude-haiku-4-5 in=10 out=202 cache_read=16626 cache_write=4570 cost=$0.0123"; got != want {
		t.Errorf("FormatEvent() = %q, want %q", got, want)
	}
	got = FormatEvent(Event{Kind: KindUsage, Usage: usage})
	if want := "[usage] in=10 out=202 cache_read=16626 cache_write=4570 cost=$0.0000"; got != want {
		t.Errorf("FormatEvent() without model = %q, want %q", got, want)
	}
}

func TestClaudeUsageEventsPriceOneHourCacheWritesOnce(t *testing.T) {
	t.Parallel()

	const model = "claude-haiku-4-5-20251001"
	usage := `"usage":{"input_tokens":8,"cache_creation_input_tokens":1314,"cache_read_input_tokens":21196,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":1314},"output_tokens":1}`
	input := strings.Join([]string{
		`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg_Y","model":"` + model + `",` + usage + `}},"api_message_id":"msg_Y"}`,
		`{"type":"assistant","message":{"id":"msg_Y","model":"` + model + `","content":[{"type":"text","text":"done"}],` + usage + `}}`,
		`{"type":"stream_event","event":{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":8,"cache_creation_input_tokens":1314,"cache_read_input_tokens":21196,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":1314},"output_tokens":78}},"api_message_id":"msg_Y"}`,
	}, "\n")

	var total float64
	for _, event := range claudeEvents(input) {
		if event.Kind == KindUsage {
			total += event.CostUSD
		}
	}
	// One-hour cache writes bill at twice the input rate, charged once even
	// though the snapshot repeats on every line of the message.
	want := (8*1.0 + 21196*0.1 + 1314*2.0 + 78*5.0) / 1e6
	if math.Abs(total-want) > 1e-12 {
		t.Errorf("summed cost = %v, want %v", total, want)
	}
}

func TestClaudeResultCostIsIncrementalWithinStream(t *testing.T) {
	t.Parallel()

	// A background subagent makes Claude print a second result. Each carries
	// the session total so far. The first two are from the real CLI run in
	// scrutineer#1159: the first result is already the full total and the
	// second adds nothing. The third is synthetic and adds new spend.
	input := strings.Join([]string{
		`{"type":"result","subtype":"success","result":"launched","total_cost_usd":0.04407415,"num_turns":2,"usage":{"input_tokens":18,"output_tokens":297}}`,
		`{"type":"result","subtype":"success","result":"hello","total_cost_usd":0.04407415,"num_turns":1,"usage":{"input_tokens":10,"output_tokens":60}}`,
		`{"type":"result","subtype":"success","result":"again","total_cost_usd":0.05,"num_turns":1,"usage":{"input_tokens":1,"output_tokens":1}}`,
	}, "\n")

	var results []Event
	for _, event := range claudeEvents(input) {
		if event.Kind == KindResult {
			results = append(results, event)
		}
	}
	if len(results) != 3 {
		t.Fatalf("results = %+v, want 3", results)
	}
	wantCost := []float64{0.04407415, 0, 0.00592585}
	var total float64
	for i, result := range results {
		if math.Abs(result.CostUSD-wantCost[i]) > 1e-12 {
			t.Errorf("result %d cost = %v, want %v", i, result.CostUSD, wantCost[i])
		}
		total += result.CostUSD
	}
	if math.Abs(total-0.05) > 1e-12 {
		t.Errorf("summed cost = %v, want the session total 0.05", total)
	}
	if results[0].SessionCostUSD != 0.04407415 || results[2].SessionCostUSD != 0.05 {
		t.Errorf("session costs = %v, %v", results[0].SessionCostUSD, results[2].SessionCostUSD)
	}
	// Tokens and turns already cover only their own result, so they pass
	// through unchanged.
	if results[1].Turns != 1 || results[1].Usage.OutputTokens != 60 {
		t.Errorf("second result = %+v", results[1])
	}
}

func TestClaudeResultWithoutCostLeavesSessionCostUnset(t *testing.T) {
	t.Parallel()

	events := claudeEvents(`{"type":"result","result":"ok","num_turns":1}`)
	if len(events) != 1 || events[0].CostUSD != 0 || events[0].SessionCostUSD != 0 {
		t.Errorf("events = %+v", events)
	}
}

func claudeLogLines(input string) []string {
	var lines []string
	for _, event := range claudeEvents(input) {
		lines = append(lines, FormatEvent(event))
	}
	return lines
}

// A subagent ends on its first task_notification, never on its Agent
// tool_result, and every line a subagent produced carries its description.
func TestClaudeStreamLabelsSubagentActivity(t *testing.T) {
	t.Parallel()

	input := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_fg","name":"Agent","input":{"description":"Audit batch A"}}]}}`,
		`{"type":"system","subtype":"task_started","task_id":"a1","tool_use_id":"toolu_fg","description":"Audit batch A","task_type":"local_agent","is_backgrounded":false}`,
		`{"type":"assistant","parent_tool_use_id":"toolu_fg","message":{"content":[{"type":"tool_use","id":"toolu_ls","name":"Bash","input":{"command":"ls"}}]}}`,
		`{"type":"user","parent_tool_use_id":"toolu_fg","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_ls","content":"a.txt"}]}}`,
		`{"type":"assistant","parent_tool_use_id":"toolu_fg","message":{"id":"msg_a","usage":{"input_tokens":10,"output_tokens":5},"content":[{"type":"text","text":"one file"}]}}`,
		`{"type":"system","subtype":"task_notification","task_id":"a1","tool_use_id":"toolu_fg","status":"completed","summary":"x"}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_fg","content":"one file"}]}}`,
		`{"type":"system","subtype":"task_started","task_id":"a2","tool_use_id":"toolu_bg","description":"Audit batch B","task_type":"local_agent","is_backgrounded":true}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_bg","content":"launched"}]}}`,
		`{"type":"assistant","parent_tool_use_id":"toolu_bg","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"/work/a.txt"}}]}}`,
		`{"type":"system","subtype":"task_notification","task_id":"a2","tool_use_id":"toolu_bg","status":"failed","summary":"x"}`,
		`{"type":"system","subtype":"task_notification","task_id":"a2","tool_use_id":"toolu_bg","status":"completed","summary":"x"}`,
		`{"type":"result","result":"ok","total_cost_usd":0.1,"num_turns":3}`,
	}, "\n")

	want := []string{
		`[agent] {"description":"Audit batch A"}`,
		"[agent:Audit batch A] started",
		"[agent:Audit batch A] [bash] ls",
		"[agent:Audit batch A] one file",
		"[agent:Audit batch A] [usage] in=10 out=5 cache_read=0 cache_write=0 cost=$0.0000",
		"[agent:Audit batch A] completed",
		"[agent:Audit batch B] started",
		"[agent:Audit batch B] [read] /work/a.txt",
		"[agent:Audit batch B] failed",
		"[result] cost=$0.1000 turns=3 ok",
	}
	if got := claudeLogLines(input); !slices.Equal(got, want) {
		t.Errorf("log lines =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestClaudeStreamWithoutSubagentsIsUnlabelled(t *testing.T) {
	t.Parallel()

	input := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"sleep 60"}}]}}`,
		`{"type":"system","subtype":"task_started","task_id":"b1","tool_use_id":"toolu_1","description":"sleep 60","task_type":"local_bash","is_backgrounded":true}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"started"}]}}`,
		`{"type":"system","subtype":"task_notification","task_id":"b1","tool_use_id":"toolu_1","status":"completed","summary":"done"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"done"}]}}`,
	}, "\n")

	events := claudeEvents(input)
	for _, event := range events {
		if event.Agent != "" || event.Kind == KindSubagent {
			t.Errorf("main-thread event labelled as a subagent: %+v", event)
		}
	}
	want := []string{"[bash] sleep 60", "done"}
	if got := claudeLogLines(input); !slices.Equal(got, want) {
		t.Errorf("log lines = %q, want %q", got, want)
	}
}

// Without task_started, a subagent's lines fall back to its tool call id, and
// a tool_result ends no subagent.
func TestClaudeStreamSubagentWithoutTaskStarted(t *testing.T) {
	t.Parallel()

	input := strings.Join([]string{
		`{"type":"assistant","parent_tool_use_id":"toolu_x","message":{"content":[{"type":"tool_use","name":"Grep","input":{"pattern":"TODO"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_x","content":"done"}]}}`,
		`{"type":"system","subtype":"task_notification","task_id":"c0","tool_use_id":"toolu_x","status":"completed"}`,
		`{"type":"system","subtype":"task_started","task_id":"c1","tool_use_id":"toolu_y","task_type":"local_agent"}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_y","content":"launched"}]}}`,
		`{"type":"system","subtype":"task_started","task_id":"c2","task_type":"local_agent","description":"no tool call"}`,
	}, "\n")

	want := []string{"[agent:toolu_x] [grep] TODO", "[agent:toolu_y] started", "[agent:no tool call] started"}
	if got := claudeLogLines(input); !slices.Equal(got, want) {
		t.Errorf("log lines = %q, want %q", got, want)
	}
}

// A subagent resumed in one stream keeps one label across both runs.
func TestClaudeStreamLabelsResumedSubagentByAgentID(t *testing.T) {
	t.Parallel()

	input := strings.Join([]string{
		`{"type":"system","subtype":"task_started","task_id":"a1","tool_use_id":"toolu_first","description":"Audit batch A","task_type":"local_agent"}`,
		`{"type":"assistant","parent_tool_use_id":"toolu_first","agent_id":"a1","message":{"content":[{"type":"text","text":"first run"}]}}`,
		`{"type":"system","subtype":"task_notification","task_id":"a1","tool_use_id":"toolu_first","status":"completed","summary":"x"}`,
		`{"type":"system","subtype":"task_started","task_id":"a1","tool_use_id":"toolu_resume","description":"Continue batch A","task_type":"local_agent"}`,
		`{"type":"assistant","parent_tool_use_id":"toolu_first","agent_id":"a1","message":{"id":"msg_r","usage":{"input_tokens":4,"output_tokens":2},"content":[{"type":"text","text":"resumed run"}]}}`,
		`{"type":"system","subtype":"task_notification","task_id":"a1","status":"completed","summary":"x"}`,
	}, "\n")

	want := []string{
		"[agent:Audit batch A] started",
		"[agent:Audit batch A] first run",
		"[agent:Audit batch A] completed",
		"[agent:Audit batch A] started",
		"[agent:Audit batch A] resumed run",
		"[agent:Audit batch A] [usage] in=4 out=2 cache_read=0 cache_write=0 cost=$0.0000",
		"[agent:Audit batch A] completed",
	}
	if got := claudeLogLines(input); !slices.Equal(got, want) {
		t.Errorf("log lines =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// After --resume, parent_tool_use_id names a call from the earlier process.
func TestClaudeStreamLabelsSubagentAcrossSessionResume(t *testing.T) {
	t.Parallel()

	input := strings.Join([]string{
		`{"type":"system","subtype":"task_started","task_id":"a1","tool_use_id":"toolu_resume","description":"Continue batch A","task_type":"local_agent"}`,
		`{"type":"assistant","parent_tool_use_id":"toolu_earlier_process","agent_id":"a1","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"ls"}}]}}`,
		`{"type":"system","subtype":"task_notification","task_id":"a1","tool_use_id":"toolu_resume","status":"stopped","summary":"x"}`,
	}, "\n")

	want := []string{
		"[agent:Continue batch A] started",
		"[agent:Continue batch A] [bash] ls",
		"[agent:Continue batch A] stopped",
	}
	if got := claudeLogLines(input); !slices.Equal(got, want) {
		t.Errorf("log lines = %q, want %q", got, want)
	}
}

func TestClaudeStreamUnknownAgentIDAndNotificationWithoutToolUseID(t *testing.T) {
	t.Parallel()

	input := strings.Join([]string{
		`{"type":"assistant","parent_tool_use_id":"toolu_gone","agent_id":"a9","message":{"content":[{"type":"text","text":"orphan"}]}}`,
		`{"type":"system","subtype":"task_started","task_id":"a2","tool_use_id":"toolu_2","description":"Audit batch B","task_type":"local_agent"}`,
		`{"type":"system","subtype":"task_notification","task_id":"a2","status":"failed","summary":"x"}`,
	}, "\n")

	want := []string{
		"[agent:a9] orphan",
		"[agent:Audit batch B] started",
		"[agent:Audit batch B] failed",
	}
	if got := claudeLogLines(input); !slices.Equal(got, want) {
		t.Errorf("log lines = %q, want %q", got, want)
	}
}

func TestClaudeParseStreamKeepsLongToolInputWhole(t *testing.T) {
	t.Parallel()

	prompt := strings.Repeat("x", 280) + "secret-0123456789abcdef0123456789abcdef" + strings.Repeat("y", 40)
	input := `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Agent","input":{"prompt":"` + prompt + `"}}]}}`

	var events []Event
	ClaudeHarness{}.ParseStream(strings.NewReader(input), func(event Event) {
		events = append(events, event)
	})
	if len(events) != 1 || events[0].Kind != KindTool {
		t.Fatalf("got events %+v", events)
	}
	want := `{"prompt":"` + prompt + `"}`
	if events[0].Text != want {
		t.Errorf("tool text = %q, want the whole raw input %q", events[0].Text, want)
	}
	if line := FormatEvent(events[0]); !strings.HasSuffix(line, fmt.Sprintf("... (%d chars)", len(want))) {
		t.Errorf("FormatEvent should still cut the rendered line: %q", line)
	}
}
