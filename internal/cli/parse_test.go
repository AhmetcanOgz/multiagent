package cli

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Gerçek bir `claude -p ... --output-format stream-json --verbose` çıktısı (session id anonimleştirildi).
func TestClaudeParseRealOutput(t *testing.T) {
	f, err := os.Open("testdata/claude_ok.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var (
		sid     string
		results []Event
		rl      *RateLimitInfo
		texts   []string
	)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		for _, ev := range (Claude{}).ParseLine(sc.Bytes()) {
			switch ev.Kind {
			case EventInit:
				sid = ev.SessionID
			case EventText:
				texts = append(texts, ev.Text)
			case EventRateLimit:
				rl = ev.RateLimit
			case EventResult:
				results = append(results, ev)
			}
		}
	}
	if sid != "11111111-2222-3333-4444-555555555555" {
		t.Errorf("session id = %q", sid)
	}
	if len(texts) != 1 || texts[0] != "pong" {
		t.Errorf("texts = %q", texts)
	}
	if rl == nil || rl.Limited || rl.Window != "five_hour" || rl.ResetsAt.IsZero() || rl.Utilization <= 0 {
		t.Errorf("rate limit = %+v", rl)
	}
	if len(results) != 1 {
		t.Fatalf("result sayısı = %d", len(results))
	}
	r := results[0]
	if r.IsError || r.Text != "pong" || r.CostUSD <= 0 || r.Usage.OutputTokens == 0 {
		t.Errorf("result = %+v", r)
	}
}

func TestClaudeRejectedRateLimit(t *testing.T) {
	line := `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1791803400,"rateLimitType":"five_hour","unifiedWindows":{"five_hour":{"utilization":1.0,"resetsAt":1791803400}}}}`
	evs := (Claude{}).ParseLine([]byte(line))
	if len(evs) != 1 || !evs[0].RateLimit.Limited || evs[0].RateLimit.Utilization != 1 {
		t.Fatalf("got %+v", evs)
	}
}

func TestCodexParse(t *testing.T) {
	lines := []string{
		`{"type":"thread.started","thread_id":"0199a213-81c0-7800-8aa1-bbab2a035a53"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"ls"}}`,
		`{"type":"item.completed","item":{"id":"item_3","type":"agent_message","text":"Done."}}`,
		`{"type":"turn.completed","usage":{"input_tokens":24763,"cached_input_tokens":24448,"output_tokens":122}}`,
	}
	var got []Event
	for _, l := range lines {
		got = append(got, (Codex{}).ParseLine([]byte(l))...)
	}
	if len(got) != 4 {
		t.Fatalf("event sayısı = %d: %+v", len(got), got)
	}
	if got[0].Kind != EventInit || got[0].SessionID != "0199a213-81c0-7800-8aa1-bbab2a035a53" {
		t.Errorf("init = %+v", got[0])
	}
	if got[1].Kind != EventTool || got[1].Text != "command_execution: ls" || got[2].Text != "Done." {
		t.Errorf("tool/text = %+v %+v", got[1], got[2])
	}
	if r := got[3]; r.Kind != EventResult || r.Usage.InputTokens != 315 || r.Usage.CachedTokens != 24448 || r.Usage.OutputTokens != 122 {
		t.Errorf("result = %+v", r)
	}

	failed := (Codex{}).ParseLine([]byte(`{"type":"turn.failed","error":{"message":"You've hit your usage limit. Try again later."}}`))
	if len(failed) != 1 || failed[0].Kind != EventResult || !failed[0].IsError || failed[0].RateLimit == nil {
		t.Errorf("turn.failed = %+v", failed)
	}
}

func TestArgs(t *testing.T) {
	c := (Claude{}).Args(Request{Prompt: "x", Model: "opus", SessionID: "s1", ExtraArgs: []string{"--permission-mode", "acceptEdits"}})
	want := "-p x --output-format stream-json --verbose --model opus --resume s1 --permission-mode acceptEdits"
	if strings.Join(c, " ") != want {
		t.Errorf("claude args = %q", strings.Join(c, " "))
	}
	x := (Codex{}).Args(Request{Prompt: "-x", Model: "m", SessionID: "t1", ExtraArgs: []string{"--sandbox", "workspace-write"}})
	if strings.Join(x, " ") != "exec --sandbox workspace-write resume --json --skip-git-repo-check -m m t1 -- -x" {
		t.Errorf("codex args = %q", strings.Join(x, " "))
	}
}

func parseFile(t *testing.T, a Adapter, path string) []Event {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var evs []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		evs = append(evs, a.ParseLine(sc.Bytes())...)
	}
	return evs
}

// Gerçek `agy -p ... --output-format stream-json` çıktıları (agy 1.3.3, yollar kısaltıldı).
func TestAntigravityParseRealOutput(t *testing.T) {
	var sid string
	var usage Usage
	var res Event
	tools, lastTool := 0, ""
	for _, ev := range parseFile(t, Antigravity{}, "testdata/antigravity_denied.jsonl") {
		usage.Add(ev.Usage)
		switch ev.Kind {
		case EventInit:
			sid = ev.SessionID
		case EventTool:
			tools++
			lastTool = ev.Text
		case EventResult:
			res = ev
		}
	}
	if sid != "d6da2905-4924-403d-b151-218b8f60e500" || tools != 3 || lastTool != "run_command: ls" {
		t.Errorf("sid=%q tools=%d lastTool=%q", sid, tools, lastTool)
	}
	if usage.InputTokens != 37548 || usage.OutputTokens != 931 {
		t.Errorf("usage = %+v", usage)
	}
	// Komut izni reddedildi ve cevap boş: başarı sayılmamalı.
	if !res.IsError || !strings.Contains(res.Text, "command") {
		t.Errorf("result = %+v", res)
	}

	var text strings.Builder
	usage, res = Usage{}, Event{}
	for _, ev := range parseFile(t, Antigravity{}, "testdata/antigravity_resume.jsonl") {
		usage.Add(ev.Usage)
		switch ev.Kind {
		case EventText:
			text.WriteString(ev.Text)
		case EventResult:
			res = ev
		}
	}
	// result.usage tüm konuşmanın toplamı (24108); yalnızca bu turun adımları sayılmalı.
	if usage.InputTokens != 12202 || usage.OutputTokens != 35 {
		t.Errorf("resume usage = %+v", usage)
	}
	if res.IsError || res.Text != "pong\n" || text.String() != "pong\n" || res.SessionID == "" {
		t.Errorf("resume result = %+v text=%q", res, text.String())
	}

	bad := (Antigravity{}).ParseLine([]byte(`{"event":"result","result":{"conversation_id":"","status":"ERROR","response":"","error":"invalid model selection"}}`))
	if len(bad) != 1 || bad[0].Kind != EventResult || !bad[0].IsError || bad[0].Text != "invalid model selection" {
		t.Errorf("error result = %+v", bad)
	}

	args := (Antigravity{}).Args(Request{Prompt: "x", Model: "m", SessionID: "c1", ExtraArgs: []string{"--mode", "accept-edits"}})
	if got := strings.Join(args, " "); got != "-p x --output-format stream-json --model m --conversation c1 --mode accept-edits" {
		t.Errorf("args = %q", got)
	}
}

func TestToolEventsCarryCommandLine(t *testing.T) {
	line := `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"go test ./...\necho ikinci satır"}},{"type":"tool_use","name":"Read","input":{"file_path":"a.go"}}]}}`
	evs := (Claude{}).ParseLine([]byte(line))
	if len(evs) != 2 || evs[0].Text != "Bash: go test ./... …" || evs[1].Text != "Read" {
		t.Errorf("claude tool events = %+v", evs)
	}
	long := toolText("x", strings.Repeat("a", 500))
	if len([]rune(long)) > 170 || !strings.HasSuffix(long, "…") {
		t.Errorf("uzun komut kısaltılmadı: %d rune", len([]rune(long)))
	}
}

func TestClaudePermissionArgs(t *testing.T) {
	got := strings.Join(ClaudePermissionArgs([]string{"go", "git status"}, []string{"sudo"}), "|")
	want := "--disallowedTools|Bash(sudo)|Bash(sudo *)|--allowedTools|Bash(go)|Bash(go *)|Bash(git status)|Bash(git status *)"
	if got != want {
		t.Errorf("args = %s", got)
	}
	if a := ClaudePermissionArgs(nil, nil); len(a) != 0 {
		t.Errorf("boş listede argüman üretildi: %v", a)
	}
}

func TestSyncAntigravityPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(path, []byte(`{"trustedWorkspaces":["/x"],"permissions":{"allow":["command(ls)","read_file(/var)","command(elle)"]}}`), 0o600)
	read := func() (allow, deny string, trusted int) {
		b, _ := os.ReadFile(path)
		var got struct {
			TrustedWorkspaces []string `json:"trustedWorkspaces"`
			Permissions       struct{ Allow, Deny []string }
		}
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		return strings.Join(got.Permissions.Allow, ","), strings.Join(got.Permissions.Deny, ","), len(got.TrustedWorkspaces)
	}

	added, removed, err := SyncAntigravityPermissions(path, []string{"ls", "go"}, []string{"sudo"})
	if err != nil || added != 2 || removed != 0 {
		t.Fatalf("added=%d removed=%d err=%v", added, removed, err)
	}
	if a, d, n := read(); a != "command(ls),read_file(/var),command(elle),command(go)" || d != "command(sudo)" || n != 1 {
		t.Errorf("allow=%s deny=%s trusted=%d", a, d, n)
	}
	if added, removed, _ := SyncAntigravityPermissions(path, []string{"ls", "go"}, []string{"sudo"}); added+removed != 0 {
		t.Errorf("ikinci eşitleme değişiklik yaptı: +%d -%d", added, removed)
	}

	// Config'den çıkarılan kurallar silinir; harness'ın hiç yönetmediği kurallara dokunulmaz.
	added, removed, err = SyncAntigravityPermissions(path, []string{"go"}, nil)
	if err != nil || added != 0 || removed != 2 {
		t.Fatalf("added=%d removed=%d err=%v", added, removed, err)
	}
	if a, d, _ := read(); a != "read_file(/var),command(elle),command(go)" || d != "" {
		t.Errorf("silme sonrası allow=%s deny=%s", a, d)
	}
}

func TestAntigravityStripsFileLinks(t *testing.T) {
	line := `{"event":"result","result":{"conversation_id":"c","status":"SUCCESS","response":"[` + "`store.go`" + `](file:///w/store.go#L40) güncellendi, bkz. [docs](https://example.com) ve [a b](file:///w/a%20b.txt)."}}`
	evs := (Antigravity{}).ParseLine([]byte(line))
	want := "`store.go` güncellendi, bkz. [docs](https://example.com) ve a b."
	if len(evs) != 1 || evs[0].Text != want {
		t.Errorf("text = %q", evs[0].Text)
	}
}
