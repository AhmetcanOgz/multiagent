package orchestrator

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Agent'lar arası iletişim İngilizce: modeller İngilizce talimatlarda daha tutarlı.
// Kullanıcıya dönen nihai rapor ise görevin yazıldığı dilde üretilir.

const plannerPrompt = `You are the orchestrator of a team of coding agents. Break the user's task into subtasks
that the agents below can execute. You may read the repository to plan well, but do NOT modify any files.

AVAILABLE AGENTS (provider: strengths):
%s

RULES
- Use as few subtasks as possible. If the task is small or cannot be split, return exactly one subtask.
- At most %d subtasks.
- Subtasks without dependencies run in parallel, possibly on the same files. Avoid two parallel subtasks editing the same file;
  use "depends_on" to order them instead.
- A subtask that needs another subtask's output must list it in "depends_on". Its output will be given to it.
- Each "prompt" must be self-contained: the agent sees only that prompt plus outputs of its dependencies.
- Write prompts in English. Pick the provider whose strengths fit best, or "" if any is fine.

Respond with ONLY this JSON, no prose, no code fences:
{"subtasks":[{"id":"st-1","title":"short title","prompt":"...","provider":"claude","depends_on":[]}]}

USER TASK:
%s`

const synthPrompt = `You are the orchestrator. Your agents finished the subtasks below for the user's task.
Write the final report for the user: what was done, key findings, anything that failed or needs the user's attention.
Be concise and concrete. Do not modify any files.
IMPORTANT: Write the report in the same language as the USER TASK.

USER TASK:
%s

SUBTASK RESULTS:
%s`

type planJSON struct {
	Subtasks []struct {
		ID        string   `json:"id"`
		Title     string   `json:"title"`
		Prompt    string   `json:"prompt"`
		Provider  string   `json:"provider"`
		DependsOn []string `json:"depends_on"`
	} `json:"subtasks"`
}

// parsePlan planlayıcı çıktısını doğrular ve alt görevlere çevirir.
// known: geçerli provider isimleri; bilinmeyen provider "" olur (herhangi biri).
func parsePlan(output string, known map[string]bool, max int) ([]*Subtask, error) {
	start, end := strings.Index(output, "{"), strings.LastIndex(output, "}")
	if start < 0 || end <= start {
		return nil, fmt.Errorf("no JSON in the output")
	}
	var p planJSON
	if err := json.Unmarshal([]byte(output[start:end+1]), &p); err != nil {
		return nil, fmt.Errorf("JSON parse: %w", err)
	}
	if len(p.Subtasks) == 0 {
		return nil, fmt.Errorf("the subtask list is empty")
	}
	if len(p.Subtasks) > max {
		return nil, fmt.Errorf("%d subtasks, limit is %d", len(p.Subtasks), max)
	}

	byID := map[string]*Subtask{}
	var out []*Subtask
	for i, s := range p.Subtasks {
		id := strings.TrimSpace(s.ID)
		if id == "" {
			id = fmt.Sprintf("st-%d", i+1)
		}
		if byID[id] != nil {
			return nil, fmt.Errorf("duplicate id %q", id)
		}
		if strings.TrimSpace(s.Prompt) == "" {
			return nil, fmt.Errorf("%s: empty prompt", id)
		}
		prov := s.Provider
		if !known[prov] {
			prov = ""
		}
		title := strings.TrimSpace(s.Title)
		if title == "" {
			title = firstWords(s.Prompt, 8)
		}
		st := &Subtask{ID: id, Title: title, Prompt: s.Prompt, Provider: prov, DependsOn: s.DependsOn, State: Pending}
		byID[id] = st
		out = append(out, st)
	}
	for _, st := range out {
		for _, d := range st.DependsOn {
			if d == st.ID {
				return nil, fmt.Errorf("%s depends on itself", st.ID)
			}
			if byID[d] == nil {
				return nil, fmt.Errorf("%s depends on unknown subtask %q", st.ID, d)
			}
		}
	}
	if cyc := findCycle(out); cyc != "" {
		return nil, fmt.Errorf("dependency cycle: %s", cyc)
	}
	return out, nil
}

// findCycle Kahn algoritmasıyla döngü arar; varsa döngüdeki id'leri döndürür.
func findCycle(sts []*Subtask) string {
	indeg := map[string]int{}
	next := map[string][]string{}
	for _, s := range sts {
		indeg[s.ID] += 0
		for _, d := range s.DependsOn {
			indeg[s.ID]++
			next[d] = append(next[d], s.ID)
		}
	}
	var q []string
	for id, n := range indeg {
		if n == 0 {
			q = append(q, id)
		}
	}
	seen := 0
	for len(q) > 0 {
		id := q[0]
		q = q[1:]
		seen++
		for _, n := range next[id] {
			if indeg[n]--; indeg[n] == 0 {
				q = append(q, n)
			}
		}
	}
	if seen == len(sts) {
		return ""
	}
	var left []string
	for id, n := range indeg {
		if n > 0 {
			left = append(left, id)
		}
	}
	sort.Strings(left)
	return strings.Join(left, ", ")
}

func firstWords(s string, n int) string {
	f := strings.Fields(s)
	if len(f) > n {
		return strings.Join(f[:n], " ") + "…"
	}
	return strings.Join(f, " ")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "\n[... truncated ...]"
}
