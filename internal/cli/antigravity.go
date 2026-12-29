package cli

import (
	"regexp"
	"strings"
)

// agy dosya adlarını [ad](file:///yol#L1) bağlantısı olarak yazar; terminal raporunda yalnızca ad kalır.
var fileLink = regexp.MustCompile(`\[([^\]]*)\]\(file://[^)\s]*\)`)

// Antigravity, Google Antigravity CLI (agy) adapter'ı.
//
//	agy -p <prompt> --output-format stream-json [--model m] [--conversation <id>]
//
// Doğrulanan event'ler (agy 1.3.3, gerçek çıktı: testdata/antigravity_*.jsonl):
//
//	{"event":"init","conversation_id":...}
//	{"event":"step_update","step_update":{"step_type":"agent_response","state":..,"text_delta":..,"usage":{..}}}
//	{"event":"step_update","step_update":{"step_type":"tool","state":"ACTIVE"|"DONE","tool_name":..}}
//	{"event":"result","result":{"status":"SUCCESS"|"ERROR","response":..,"error":..,"usage":{..},"denied_actions":[..]}}
//
// Headless modda izin sorulamaz: kabuk komutları settings.json'daki permissions.allow
// kuralı ya da --dangerously-skip-permissions olmadan reddedilir (denied_actions).
type Antigravity struct{}

func (Antigravity) Name() string          { return "antigravity" }
func (Antigravity) DefaultBinary() string { return "agy" }

func (Antigravity) Args(req Request) []string {
	args := []string{"-p", req.Prompt, "--output-format", "stream-json"}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.SessionID != "" {
		args = append(args, "--conversation", req.SessionID)
	}
	return append(args, req.ExtraArgs...)
}

func (Antigravity) ParseLine(line []byte) []Event {
	m, ok := decode(line)
	if !ok {
		return nil
	}
	switch str(m, "event") {
	case "init":
		return []Event{{Kind: EventInit, SessionID: str(m, "conversation_id")}}
	case "step_update":
		s := obj(m, "step_update")
		switch str(s, "step_type") {
		case "tool":
			if str(s, "state") == "ACTIVE" {
				cmd := str(obj(obj(s, "tool_info"), "parameters"), "CommandLine")
				return []Event{{Kind: EventTool, Text: toolText(str(s, "tool_name"), cmd)}}
			}
		case "agent_response":
			u := obj(s, "usage")
			if u == nil && str(s, "text_delta") == "" {
				return nil
			}
			// result.usage resume'da tüm konuşmanın toplamı; bu turun kullanımı adımlardan toplanır.
			return []Event{{Kind: EventText, Text: str(s, "text_delta"), Delta: true, Usage: Usage{
				InputTokens:  int(num(u, "input_tokens")),
				OutputTokens: int(num(u, "output_tokens")),
				CachedTokens: int(num(u, "cache_read_tokens")),
			}}}
		}
	case "result":
		r := obj(m, "result")
		ev := Event{Kind: EventResult, Text: fileLink.ReplaceAllString(str(r, "response"), "$1"), SessionID: str(r, "conversation_id")}
		if str(r, "status") != "SUCCESS" {
			ev.IsError, ev.Text = true, str(r, "error")
		} else if denied := deniedActions(r); ev.Text == "" && denied != "" {
			ev.IsError, ev.Denied, ev.Text = true, true, "permission denied (cannot ask for approval in headless mode): "+denied
		}
		if ev.IsError && LooksRateLimited(ev.Text) {
			ev.RateLimit = &RateLimitInfo{Limited: true}
		}
		return []Event{ev}
	}
	return nil
}

func deniedActions(r map[string]any) string {
	list, _ := r["denied_actions"].([]any)
	var out []string
	for _, d := range list {
		if dm, ok := d.(map[string]any); ok {
			out = append(out, str(dm, "action"))
		}
	}
	return strings.Join(out, ", ")
}
