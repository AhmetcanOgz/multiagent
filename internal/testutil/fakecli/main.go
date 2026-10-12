// fakecli testler ve demo için sahte agent CLI'ı.
// claude, codex veya antigravity adıyla (symlink) çağrılınca o CLI'ın headless JSON formatını basar.
//
// Env:
//
//	FAKE_ACCOUNT          hesap adı (lane env'inden gelir)
//	FAKE_MODE             ok | ratelimit | fail | hang | noresult | denied (varsayılan ok)
//	                      denied: antigravity ilk turda izinsiz komut dener, resume edilince başarır
//	FAKE_MODE_<ACCOUNT>   hesaba özel mod, FAKE_MODE'u ezer
//	FAKE_DELAY_MS         iş görevlerinde bekleme
//	FAKE_TOUCH            iş görevi (beklemeden sonra) bu dosyayı oluşturur
//	FAKE_PLAN             planlayıcı çıktısı (JSON); yoksa varsayılan 3 adımlı plan
//	FAKE_LOG              her çağrı için bir satır eklenecek dosya
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const defaultPlan = `{"subtasks":[
 {"id":"st-1","title":"Analiz","prompt":"Analyze the code","provider":"claude","depends_on":[]},
 {"id":"st-2","title":"Testler","prompt":"Write the tests","provider":"codex","depends_on":[]},
 {"id":"st-3","title":"Dokümantasyon","prompt":"Write the docs","provider":"antigravity","depends_on":["st-1","st-2"]}]}`

func main() {
	name := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
	args := os.Args[1:]
	prompt, resume := parseArgs(name, args)
	account := os.Getenv("FAKE_ACCOUNT")

	mode := os.Getenv("FAKE_MODE")
	if m := os.Getenv("FAKE_MODE_" + strings.ToUpper(account)); m != "" {
		mode = m
	}
	if mode == "" {
		mode = "ok"
	}

	kind, text := "work", ""
	switch {
	case strings.Contains(prompt, "orchestrator of a team"):
		kind, mode = "plan", planMode()
		text = os.Getenv("FAKE_PLAN")
		if text == "" {
			text = defaultPlan
		}
	case strings.Contains(prompt, "Your agents finished"):
		kind, mode = "synth", planMode()
		text = fmt.Sprintf("RAPOR: %d alt görev özetlendi", strings.Count(prompt, "\n### "))
	default:
		task := prompt
		if i := strings.Index(prompt, "TASK:\n"); i >= 0 {
			task = prompt[i+6:]
		}
		text = "done: " + strings.SplitN(task, "\n", 2)[0]
		if strings.Contains(prompt, "OUTPUTS OF PREREQUISITE SUBTASKS") {
			text += " (with context)"
		}
		for marker, tag := range map[string]string{"VERIFY OUTPUT:\n": "fix", "DENIED COMMAND: ": "denied"} {
			if _, out, ok := strings.Cut(prompt, marker); ok {
				text += " (" + tag + ": " + strings.SplitN(out, "\n", 2)[0] + ")"
			}
		}
		if _, out, ok := strings.Cut(prompt, "ALLOWED COMMAND PREFIXES: "); ok {
			text += " (allowed: " + strings.SplitN(out, "\n", 2)[0] + ")"
		}
		if ms, _ := strconv.Atoi(os.Getenv("FAKE_DELAY_MS")); ms > 0 {
			time.Sleep(time.Duration(ms) * time.Millisecond)
		}
		if f := os.Getenv("FAKE_TOUCH"); f != "" {
			os.WriteFile(f, nil, 0o644)
		}
	}

	if f := os.Getenv("FAKE_LOG"); f != "" {
		if fh, err := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintf(fh, "%s %s %s %s resume=%s\n", name, account, kind, mode, resume)
			fh.Close()
		}
	}

	if mode == "hang" {
		time.Sleep(time.Hour)
	}

	sid := resume
	if sid == "" {
		sid = fmt.Sprintf("%s-%s-%d", name, account, time.Now().UnixNano())
	}
	switch name {
	case "claude":
		claude(mode, sid, text)
	case "codex":
		codex(mode, sid, text)
	case "antigravity":
		antigravity(mode, sid, text, resume != "")
	default:
		fmt.Fprintln(os.Stderr, "fakecli: bilinmeyen ad", name)
		os.Exit(2)
	}
}

// planMode planlayıcı ve rapor çağrıları yalnızca FAKE_PLANNER_MODE ile bozulur.
func planMode() string {
	if m := os.Getenv("FAKE_PLANNER_MODE"); m != "" {
		return m
	}
	return "ok"
}

func parseArgs(name string, args []string) (prompt, resume string) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-p":
			if i+1 < len(args) {
				prompt = args[i+1]
			}
		case "--resume", "--conversation":
			if i+1 < len(args) {
				resume = args[i+1]
			}
		case "--":
			if i+1 < len(args) {
				prompt = args[i+1]
			}
		}
	}
	if name == "codex" {
		// exec [extra] resume ... <sid> -- <prompt>
		resumed := false
		for i, a := range args {
			switch {
			case a == "resume":
				resumed = true
			case a == "--sandbox" && resumed:
				// Gerçek codex gibi: resume alt komutu --sandbox kabul etmez.
				fmt.Fprintln(os.Stderr, "error: unexpected argument '--sandbox' found")
				os.Exit(2)
			case a == "--" && resumed && i > 0:
				resume = args[i-1]
			}
			if a == "--" {
				break
			}
		}
	}
	return
}

func emit(v any) {
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

type m = map[string]any

func claude(mode, sid, text string) {
	emit(m{"type": "system", "subtype": "init", "session_id": sid})
	switch mode {
	case "ratelimit":
		emit(m{"type": "rate_limit_event", "rate_limit_info": m{"status": "rejected", "resetsAt": time.Now().Add(2 * time.Second).Unix(), "rateLimitType": "five_hour",
			"unifiedWindows": m{"five_hour": m{"utilization": 1.0}}}})
		emit(m{"type": "result", "subtype": "error_during_execution", "is_error": true, "result": "You've hit your limit", "session_id": sid})
		return
	case "fail":
		emit(m{"type": "result", "subtype": "error_during_execution", "is_error": true, "result": "boom", "session_id": sid})
		return
	case "noresult":
		os.Exit(1)
	}
	emit(m{"type": "rate_limit_event", "rate_limit_info": m{"status": "allowed", "rateLimitType": "five_hour", "unifiedWindows": m{"five_hour": m{"utilization": 0.42}}}})
	emit(m{"type": "assistant", "message": m{"content": []m{{"type": "tool_use", "name": "Read"}, {"type": "text", "text": text}}}})
	emit(m{"type": "result", "subtype": "success", "is_error": false, "result": text, "session_id": sid,
		"total_cost_usd": 0.01, "usage": m{"input_tokens": 100, "output_tokens": 20}})
}

func codex(mode, sid, text string) {
	emit(m{"type": "thread.started", "thread_id": sid})
	emit(m{"type": "turn.started"})
	switch mode {
	case "ratelimit":
		emit(m{"type": "turn.failed", "error": m{"message": "You've hit your usage limit"}})
		return
	case "fail":
		emit(m{"type": "turn.failed", "error": m{"message": "boom"}})
		return
	case "noresult":
		os.Exit(1)
	}
	emit(m{"type": "item.completed", "item": m{"type": "command_execution", "command": "ls"}})
	emit(m{"type": "item.completed", "item": m{"type": "agent_message", "text": text}})
	emit(m{"type": "turn.completed", "usage": m{"input_tokens": 200, "cached_input_tokens": 50, "output_tokens": 30}})
}

func antigravity(mode, sid, text string, resumed bool) {
	switch mode {
	case "ratelimit":
		emit(m{"event": "result", "result": m{"conversation_id": "", "status": "ERROR", "response": "", "error": "429 RESOURCE_EXHAUSTED"}})
		return
	case "fail":
		emit(m{"event": "result", "result": m{"conversation_id": "", "status": "ERROR", "response": "", "error": "boom"}})
		return
	case "noresult":
		os.Exit(1)
	}
	usage := m{"input_tokens": 60, "output_tokens": 15, "cache_read_tokens": 0}
	emit(m{"event": "init", "conversation_id": sid})
	if mode == "denied" && !resumed {
		tool := m{"step_type": "tool", "tool_name": "run_command", "tool_info": m{"name": "run_command", "parameters": m{"CommandLine": "rm -rf build"}}}
		tool["state"] = "ACTIVE"
		emit(m{"event": "step_update", "step_update": tool})
		tool["state"] = "ERROR"
		emit(m{"event": "step_update", "step_update": tool})
		emit(m{"event": "result", "result": m{"conversation_id": sid, "status": "SUCCESS", "response": "",
			"denied_actions": []m{{"action": "command", "display_name": "RunCommand"}}}})
		return
	}
	emit(m{"event": "step_update", "step_update": m{"step_type": "tool", "state": "ACTIVE", "tool_name": "view_file"}})
	emit(m{"event": "step_update", "step_update": m{"step_type": "tool", "state": "DONE", "tool_name": "view_file"}})
	emit(m{"event": "step_update", "step_update": m{"step_type": "agent_response", "state": "DONE", "text_delta": text, "usage": usage}})
	// Gerçek agy gibi: result.usage konuşmanın toplamıdır, adapter bunu saymamalı.
	emit(m{"event": "result", "result": m{"conversation_id": sid, "status": "SUCCESS", "response": text, "usage": m{"input_tokens": 9999, "output_tokens": 9999}}})
}
