package cli

import "time"

// Claude, Claude Code CLI adapter'ı.
//
//	claude -p <prompt> --output-format stream-json --verbose [--model m] [--resume id | --session-id id]
//
// Doğrulanan event'ler (Claude Code 2.1.x):
//
//	{"type":"system","subtype":"init","session_id":...}
//	{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":<unix>,"rateLimitType":"five_hour","unifiedWindows":{...}}}
//	{"type":"assistant","message":{"content":[{"type":"text","text":...}]}}
//	{"type":"result","subtype":"success","is_error":false,"result":...,"session_id":...,"total_cost_usd":...,"usage":{...}}
type Claude struct{}

func (Claude) Name() string          { return "claude" }
func (Claude) DefaultBinary() string { return "claude" }

func (Claude) Args(req Request) []string {
	args := []string{"-p", req.Prompt, "--output-format", "stream-json", "--verbose"}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.SessionID != "" {
		args = append(args, "--resume", req.SessionID)
	} else if req.NewSessionID != "" {
		args = append(args, "--session-id", req.NewSessionID)
	}
	return append(args, req.ExtraArgs...)
}

func (Claude) ParseLine(line []byte) []Event {
	m, ok := decode(line)
	if !ok {
		return nil
	}
	switch str(m, "type") {
	case "system":
		if str(m, "subtype") == "init" {
			return []Event{{Kind: EventInit, SessionID: str(m, "session_id")}}
		}
	case "rate_limit_event":
		info := obj(m, "rate_limit_info")
		if info == nil {
			return nil
		}
		rl := &RateLimitInfo{
			Window: str(info, "rateLimitType"),
		}
		status := str(info, "status")
		// "allowed" ve "allowed_warning" dışındaki her durum ret demek.
		rl.Limited = status != "" && status != "allowed" && status != "allowed_warning"
		if ts := num(info, "resetsAt"); ts > 0 {
			rl.ResetsAt = time.Unix(int64(ts), 0)
		}
		// En dolu pencerenin kullanım oranını al.
		for _, w := range obj(info, "unifiedWindows") {
			if wm, ok := w.(map[string]any); ok {
				if u := num(wm, "utilization"); u > rl.Utilization {
					rl.Utilization = u
				}
			}
		}
		return []Event{{Kind: EventRateLimit, RateLimit: rl}}
	case "assistant":
		msg := obj(m, "message")
		var evs []Event
		content, _ := msg["content"].([]any)
		for _, c := range content {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			switch str(cm, "type") {
			case "text":
				if t := str(cm, "text"); t != "" {
					evs = append(evs, Event{Kind: EventText, Text: t})
				}
			case "tool_use":
				evs = append(evs, Event{Kind: EventTool, Text: toolText(str(cm, "name"), str(obj(cm, "input"), "command"))})
			}
		}
		return evs
	case "result":
		u := obj(m, "usage")
		ev := Event{
			Kind:      EventResult,
			Text:      str(m, "result"),
			SessionID: str(m, "session_id"),
			CostUSD:   num(m, "total_cost_usd"),
			IsError:   m["is_error"] == true || (str(m, "subtype") != "" && str(m, "subtype") != "success"),
			Usage: Usage{
				InputTokens:  int(num(u, "input_tokens")),
				OutputTokens: int(num(u, "output_tokens")),
				CachedTokens: int(num(u, "cache_read_input_tokens")),
			},
		}
		if ev.IsError && LooksRateLimited(ev.Text) {
			ev.RateLimit = &RateLimitInfo{Limited: true}
		}
		return []Event{ev}
	}
	return nil
}
