package cli

// Codex, OpenAI Codex CLI adapter'ı.
//
//	codex exec [extra_args] --json --skip-git-repo-check [-m model] -- <prompt>
//	codex exec [extra_args] resume --json --skip-git-repo-check [-m model] <session_id> -- <prompt>
//
// Doğrulanan event'ler (codex-cli 0.16x):
//
//	{"type":"thread.started","thread_id":...}
//	{"type":"item.completed","item":{"type":"agent_message","text":...}}
//	{"type":"turn.completed","usage":{"input_tokens":..,"cached_input_tokens":..,"output_tokens":..}}
//	{"type":"turn.failed","error":{"message":...}}
//	{"type":"error","message":...}
//
// Auth: varsayılan olarak `codex login` ile kaydedilmiş oturumu kullanır.
type Codex struct{}

func (Codex) Name() string          { return "codex" }
func (Codex) DefaultBinary() string { return "codex" }

func (Codex) Args(req Request) []string {
	// extra_args "resume"dan önce gelmeli: --sandbox gibi exec flag'lerini resume alt komutu kabul etmez.
	args := append([]string{"exec"}, req.ExtraArgs...)
	if req.SessionID != "" {
		args = append(args, "resume")
	}
	args = append(args, "--json", "--skip-git-repo-check")
	if req.Model != "" {
		args = append(args, "-m", req.Model)
	}
	if req.SessionID != "" {
		args = append(args, req.SessionID)
	}
	// "--" sonrası prompt, '-' ile başlasa bile flag sanılmaz.
	return append(args, "--", req.Prompt)
}

func (Codex) ParseLine(line []byte) []Event {
	m, ok := decode(line)
	if !ok {
		return nil
	}
	switch str(m, "type") {
	case "thread.started":
		return []Event{{Kind: EventInit, SessionID: str(m, "thread_id")}}
	case "item.completed":
		item := obj(m, "item")
		switch str(item, "type") {
		case "agent_message":
			return []Event{{Kind: EventText, Text: str(item, "text")}}
		case "command_execution", "file_change", "mcp_tool_call", "web_search":
			return []Event{{Kind: EventTool, Text: toolText(str(item, "type"), str(item, "command"))}}
		}
	case "turn.completed":
		u := obj(m, "usage")
		cached := int(num(u, "cached_input_tokens"))
		// Codex input_tokens cache'i de içerir; Claude gibi cache hariç sayıya indir.
		return []Event{{Kind: EventResult, Usage: Usage{
			InputTokens:  max(int(num(u, "input_tokens"))-cached, 0),
			OutputTokens: int(num(u, "output_tokens")),
			CachedTokens: cached,
		}}}
	case "turn.failed":
		msg := str(obj(m, "error"), "message")
		return []Event{errorEvent(msg, true)}
	case "error":
		return []Event{errorEvent(str(m, "message"), false)}
	}
	return nil
}

// errorEvent final=true ise turu bitiren bir sonuç, değilse ara hata üretir.
func errorEvent(msg string, final bool) Event {
	ev := Event{Kind: EventError, Text: msg, IsError: true}
	if final {
		ev.Kind = EventResult
	}
	if LooksRateLimited(msg) {
		ev.RateLimit = &RateLimitInfo{Limited: true}
	}
	return ev
}
