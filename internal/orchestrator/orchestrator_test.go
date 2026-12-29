package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AhmetcanOgz/multiagent/internal/cli"
	"github.com/AhmetcanOgz/multiagent/internal/limits"
	"github.com/AhmetcanOgz/multiagent/internal/pool"
	"github.com/AhmetcanOgz/multiagent/internal/testutil"
)

type laneSpec struct {
	provider, account string
	agents            int
	env               []string
}

type harness struct {
	o   *Orchestrator
	log string
}

// calls sahte CLI'ın kayıt dosyasından satırları döndürür.
func (h harness) calls(t *testing.T) []string {
	b, err := os.ReadFile(h.log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func newHarness(t *testing.T, lanes []laneSpec, planner *laneSpec, opt Options, bud *limits.Budget) harness {
	t.Helper()
	bin := testutil.FakeBin(t)
	logf := filepath.Join(t.TempDir(), "calls.log")
	mk := func(s laneSpec) *pool.Lane {
		a, _ := cli.ForProvider(s.provider)
		env := append([]string{"FAKE_ACCOUNT=" + s.account, "FAKE_LOG=" + logf}, s.env...)
		return &pool.Lane{Provider: s.provider, Account: s.account, Adapter: a, Binary: filepath.Join(bin, s.provider), Env: env}
	}
	p := pool.New()
	for _, s := range lanes {
		p.Add(mk(s), s.agents)
	}
	var pw *pool.Worker
	if planner != nil {
		pw = pool.NewWorker("planner", mk(*planner))
	}
	if opt.TaskTimeout == 0 {
		opt.TaskTimeout = 10 * time.Second
	}
	if opt.Priority == nil {
		opt.Priority = []string{"claude", "codex", "antigravity"}
	}
	br := limits.NewBreaker(limits.BreakerConfig{Cooldown: time.Minute, SoftUtilization: 0.9})
	return harness{o: New(p, pw, br, bud, opt, nil), log: logf}
}

func execute(t *testing.T, h harness, task string) JobInfo {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return h.o.Execute(ctx, task)
}

func subtask(ji JobInfo, id string) SubtaskInfo {
	for _, s := range ji.Subtasks {
		if s.ID == id {
			return s
		}
	}
	return SubtaskInfo{}
}

func TestPlanRunsParallelThenDependent(t *testing.T) {
	plannerLane := laneSpec{provider: "claude", account: "a"}
	h := newHarness(t, []laneSpec{
		{"claude", "a", 1, []string{"FAKE_DELAY_MS=300"}},
		{"codex", "a", 1, []string{"FAKE_DELAY_MS=300"}},
		{"antigravity", "a", 1, nil},
	}, &plannerLane, Options{Synthesize: true}, nil)

	ji := execute(t, h, "README yaz ve testleri düzelt")
	if ji.State != Done {
		t.Fatalf("job %s: %s", ji.State, ji.Err)
	}
	s1, s2, s3 := subtask(ji, "st-1"), subtask(ji, "st-2"), subtask(ji, "st-3")
	if s1.WorkerID != "claude-a-1" || s2.WorkerID != "codex-a-1" || s3.WorkerID != "antigravity-a-1" {
		t.Errorf("provider tercihleri uyulmadı: %s %s %s", s1.WorkerID, s2.WorkerID, s3.WorkerID)
	}
	if !s2.Started.Before(s1.Ended) || !s1.Started.Before(s2.Ended) {
		t.Error("st-1 ve st-2 paralel çalışmadı")
	}
	if s3.Started.Before(s1.Ended) || s3.Started.Before(s2.Ended) {
		t.Error("st-3 bağımlılıklarını beklemedi")
	}
	if !strings.HasSuffix(s3.Output, "(with context)") {
		t.Errorf("st-3 bağımlılık çıktısını almadı: %q", s3.Output)
	}
	if ji.Report != "RAPOR: 3 alt görev özetlendi" {
		t.Errorf("rapor = %q", ji.Report)
	}
}

func TestRateLimitedAccountFailsOver(t *testing.T) {
	h := newHarness(t, []laneSpec{
		{"claude", "a", 1, []string{"FAKE_MODE=ratelimit"}},
		{"claude", "b", 1, nil},
	}, nil, Options{MaxAttempts: 1}, nil)

	ji := execute(t, h, "bir iş")
	if ji.State != Done {
		t.Fatalf("job %s: %s", ji.State, ji.Err)
	}
	st := ji.Subtasks[0]
	if st.WorkerID != "claude-b-1" {
		t.Errorf("iş b hesabına kaymadı: %s", st.WorkerID)
	}
	// Limit denemesi MaxAttempts=1 hakkını yememeli.
	if st.Attempts != 1 {
		t.Errorf("deneme = %d", st.Attempts)
	}
	lanes := h.o.breaker.Snapshot()
	if lanes["claude/a"].State != limits.Open || lanes["claude/b"].State != limits.Closed {
		t.Errorf("breaker = %+v", lanes)
	}
	if got := h.calls(t); len(got) != 2 || !strings.HasPrefix(got[0], "claude a work ratelimit") {
		t.Errorf("çağrılar = %q", got)
	}
}

func TestSoftLimitPrefersCoolerAccount(t *testing.T) {
	h := newHarness(t, []laneSpec{{"claude", "a", 1, nil}, {"claude", "b", 1, nil}}, nil, Options{}, nil)
	h.o.breaker.ObserveRateLimit("claude/a", &cli.RateLimitInfo{Utilization: 0.97})
	ji := execute(t, h, "iş")
	if ji.Subtasks[0].WorkerID != "claude-b-1" {
		t.Errorf("dolu hesap tercih edildi: %s", ji.Subtasks[0].WorkerID)
	}
}

func TestFailureRetriesThenSkipsDependents(t *testing.T) {
	planner := laneSpec{provider: "claude", account: "p", env: []string{
		`FAKE_PLAN={"subtasks":[{"id":"st-1","prompt":"build","provider":"codex"},{"id":"st-2","prompt":"deploy","depends_on":["st-1"]}]}`,
	}}
	h := newHarness(t, []laneSpec{{"codex", "a", 1, []string{"FAKE_MODE=fail"}}}, &planner,
		Options{MaxAttempts: 2, Synthesize: true}, nil)

	ji := execute(t, h, "kur ve yayınla")
	if ji.State != Failed {
		t.Fatalf("job durumu %s", ji.State)
	}
	s1, s2 := subtask(ji, "st-1"), subtask(ji, "st-2")
	if s1.State != Failed || s1.Attempts != 2 || s1.Err != "boom" {
		t.Errorf("st-1 = %+v", s1)
	}
	if s2.State != Skipped {
		t.Errorf("st-2 = %s", s2.State)
	}
	if !strings.Contains(ji.Report, "RAPOR") {
		t.Errorf("başarısızlıkta da rapor üretilmeli: %q", ji.Report)
	}
}

func TestInvalidPlanFallsBackToSingleTask(t *testing.T) {
	planner := laneSpec{provider: "claude", account: "p", env: []string{"FAKE_PLAN=bunu json sanma"}}
	h := newHarness(t, []laneSpec{{"codex", "a", 1, nil}}, &planner, Options{}, nil)
	ji := execute(t, h, "tek iş")
	if ji.State != Done || len(ji.Subtasks) != 1 || ji.Report != "done: tek iş" {
		t.Fatalf("job = %+v", ji)
	}
}

func TestPlannerFailureFallsBack(t *testing.T) {
	planner := laneSpec{provider: "claude", account: "p", env: []string{"FAKE_PLANNER_MODE=fail"}}
	h := newHarness(t, []laneSpec{{"antigravity", "a", 1, nil}}, &planner, Options{}, nil)
	ji := execute(t, h, "iş")
	if ji.State != Done || len(ji.Subtasks) != 1 {
		t.Fatalf("job = %+v", ji)
	}
}

func TestTimeout(t *testing.T) {
	h := newHarness(t, []laneSpec{{"claude", "a", 1, []string{"FAKE_MODE=hang"}}}, nil,
		Options{TaskTimeout: 200 * time.Millisecond, MaxAttempts: 1}, nil)
	ji := execute(t, h, "takılan iş")
	if ji.State != Failed || !strings.Contains(ji.Subtasks[0].Err, "timed out") {
		t.Fatalf("job = %+v", ji)
	}
}

func TestCancel(t *testing.T) {
	h := newHarness(t, []laneSpec{{"claude", "a", 1, []string{"FAKE_MODE=hang"}}}, nil, Options{}, nil)
	j := h.o.Submit(context.Background(), "uzun iş")
	deadline := time.Now().Add(5 * time.Second)
	for {
		ji := j.Info()
		if len(ji.Subtasks) > 0 && ji.Subtasks[0].State == Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("alt görev başlamadı")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !h.o.Cancel(j.ID) {
		t.Fatal("job bulunamadı")
	}
	select {
	case <-j.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("iptal edilen job bitmedi")
	}
	if ji := j.Info(); ji.State != Cancelled || ji.Subtasks[0].State != Cancelled {
		t.Fatalf("durum = %s / %s", ji.State, ji.Subtasks[0].State)
	}
	// Worker serbest kalmış olmalı.
	if w := h.o.pool.Workers()[0]; w.Status != pool.StatusIdle {
		t.Errorf("worker durumu %s", w.Status)
	}
}

func TestBudgetStopsNewWork(t *testing.T) {
	planner := laneSpec{provider: "claude", account: "p"}
	h := newHarness(t, []laneSpec{{"codex", "a", 1, nil}}, &planner, Options{}, &limits.Budget{MaxTokens: 50})
	ji := execute(t, h, "pahalı iş")
	if ji.State != Failed {
		t.Fatalf("job %s", ji.State)
	}
	for _, s := range ji.Subtasks {
		if s.State == Failed && !strings.Contains(s.Err, "budget") {
			t.Errorf("%s hatası bütçe değil: %s", s.ID, s.Err)
		}
	}
	for _, c := range h.calls(t) {
		if strings.Contains(c, " work ") {
			t.Errorf("bütçe aşıldıktan sonra iş çalıştı: %s", c)
		}
	}
}

func TestSnapshotListsAllLanes(t *testing.T) {
	planner := laneSpec{provider: "claude", account: "p"}
	h := newHarness(t, []laneSpec{{"codex", "a", 2, nil}, {"antigravity", "a", 1, nil}}, &planner, Options{}, nil)
	s := h.o.Snapshot()
	if len(s.Workers) != 3 || s.Planner == nil || len(s.Lanes) != 3 {
		t.Fatalf("snapshot = %+v", s)
	}
}

func TestParsePlan(t *testing.T) {
	known := map[string]bool{"claude": true, "codex": true}
	ok := `Plan:
{"subtasks":[{"id":"a","prompt":"x","provider":"claude"},{"id":"b","prompt":"y","provider":"cursor","depends_on":["a"]}]}
bitti`
	sts, err := parsePlan(ok, known, 8)
	if err != nil {
		t.Fatal(err)
	}
	if sts[1].Provider != "" || sts[1].Title == "" || sts[0].State != Pending {
		t.Errorf("subtasks = %+v %+v", sts[0], sts[1])
	}

	bad := map[string]string{
		"döngü":      `{"subtasks":[{"id":"a","prompt":"x","depends_on":["b"]},{"id":"b","prompt":"y","depends_on":["a"]}]}`,
		"kendine":    `{"subtasks":[{"id":"a","prompt":"x","depends_on":["a"]}]}`,
		"bilinmeyen": `{"subtasks":[{"id":"a","prompt":"x","depends_on":["z"]}]}`,
		"tekrar":     `{"subtasks":[{"id":"a","prompt":"x"},{"id":"a","prompt":"y"}]}`,
		"boş prompt": `{"subtasks":[{"id":"a","prompt":"  "}]}`,
		"boş liste":  `{"subtasks":[]}`,
		"json yok":   `tamam`,
		"çok fazla":  `{"subtasks":[{"prompt":"1"},{"prompt":"2"},{"prompt":"3"}]}`,
	}
	for name, in := range bad {
		if _, err := parsePlan(in, known, 2); err == nil {
			t.Errorf("%s: hata bekleniyordu", name)
		}
	}
}

func TestVerifyFailureResumesSameWorker(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	verify := "test -f '" + marker + "' || { touch '" + marker + "'; echo FAIL-OUT; exit 1; }"
	h := newHarness(t, []laneSpec{{"claude", "a", 2, nil}}, nil, Options{Verify: verify}, nil)

	ji := execute(t, h, "bir iş")
	if ji.State != Done {
		t.Fatalf("job %s: %s", ji.State, ji.Err)
	}
	st := ji.Subtasks[0]
	if st.Attempts != 2 {
		t.Errorf("deneme = %d", st.Attempts)
	}
	if !strings.HasSuffix(st.Output, "(fix: FAIL-OUT)") {
		t.Errorf("doğrulama çıktısı agent'a gitmedi: %q", st.Output)
	}
	got := h.calls(t)
	if len(got) != 2 || !strings.HasSuffix(got[0], "resume=") || !strings.Contains(got[1], "resume=claude-a-") {
		t.Errorf("çağrılar = %q", got)
	}
	for _, w := range h.o.pool.Workers() {
		if w.Status != pool.StatusIdle {
			t.Errorf("%s serbest kalmadı", w.ID)
		}
	}
}

func TestVerifyKeepsFailingMarksSubtaskFailed(t *testing.T) {
	h := newHarness(t, []laneSpec{{"codex", "a", 1, nil}}, nil,
		Options{Verify: "echo nope; exit 1", MaxAttempts: 2}, nil)

	ji := execute(t, h, "bir iş")
	if ji.State != Failed {
		t.Fatalf("job %s", ji.State)
	}
	st := ji.Subtasks[0]
	if st.State != Failed || st.Attempts != 2 || !strings.Contains(st.Err, "verification") || !strings.Contains(st.Err, "nope") {
		t.Errorf("st = %+v", st)
	}
	if !strings.Contains(ji.Report, "verification failed") || !strings.Contains(ji.Report, "(fix: nope)") {
		t.Errorf("rapor hata ve agent'ın son çıktısını içermeli: %q", ji.Report)
	}
	if w := h.o.pool.Workers()[0]; w.Status != pool.StatusIdle {
		t.Errorf("worker durumu %s", w.Status)
	}
}

func TestSingleSubtaskPromptAsksForTaskLanguage(t *testing.T) {
	o := &Orchestrator{}
	single := &Job{Task: "README dosyasını güncelle", Subtasks: []*Subtask{{ID: "st-1", Prompt: "Update the README"}}}
	p := o.buildPrompt(single, single.Subtasks[0])
	if !strings.Contains(p, "same language") || !strings.Contains(p, single.Task) {
		t.Errorf("tek alt görevde dil talimatı yok: %q", p)
	}

	multi := &Job{Task: single.Task, Subtasks: []*Subtask{{ID: "st-1", Prompt: "a"}, {ID: "st-2", Prompt: "b"}}}
	if p := o.buildPrompt(multi, multi.Subtasks[0]); strings.Contains(p, "same language") {
		t.Errorf("çok alt görevde raporu planlayıcı yazar, dil talimatı olmamalı: %q", p)
	}
}

func TestStartFailureDoesNotRetry(t *testing.T) {
	a, _ := cli.ForProvider("claude")
	p := pool.New()
	p.Add(&pool.Lane{Provider: "claude", Account: "a", Adapter: a, Binary: filepath.Join(t.TempDir(), "yok")}, 1)
	br := limits.NewBreaker(limits.BreakerConfig{Cooldown: time.Minute})
	h := harness{o: New(p, nil, br, nil, Options{MaxAttempts: 3, Priority: []string{"claude"}}, nil)}

	ji := execute(t, h, "bir iş")
	st := ji.Subtasks[0]
	if ji.State != Failed || st.Attempts != 1 || !strings.Contains(st.Err, "could not be started") {
		t.Fatalf("st = %+v", st)
	}
}

func TestShortTaskSkipsPlanner(t *testing.T) {
	planner := laneSpec{provider: "claude", account: "p"}
	h := newHarness(t, []laneSpec{{"claude", "a", 1, nil}, {"codex", "a", 1, nil}, {"antigravity", "a", 1, nil}}, &planner,
		Options{PlanMinWords: 4}, nil)

	if ji := execute(t, h, "kısa bir iş"); ji.State != Done || len(ji.Subtasks) != 1 {
		t.Fatalf("kısa görev = %+v", ji)
	}
	for _, c := range h.calls(t) {
		if strings.Contains(c, " plan ") {
			t.Errorf("kısa görevde planlayıcı çağrıldı: %s", c)
		}
	}
	if ji := execute(t, h, "bu görev dört kelimeden uzun"); len(ji.Subtasks) != 3 {
		t.Errorf("uzun görev planlanmadı: %d alt görev", len(ji.Subtasks))
	}
}

func TestVerboseLogsToolCalls(t *testing.T) {
	logged := func(verbose bool) bool {
		h := newHarness(t, []laneSpec{{"claude", "a", 1, nil}}, nil, Options{Verbose: verbose}, nil)
		execute(t, h, "bir iş")
		for _, e := range h.o.Log.Tail(0) {
			if strings.Contains(e.Text, "tool: Read") {
				return true
			}
		}
		return false
	}
	if !logged(true) {
		t.Error("verbose modda araç çağrısı loglanmadı")
	}
	if logged(false) {
		t.Error("verbose kapalıyken araç çağrısı loglandı")
	}
}

func TestDeniedCommandResumesSameSession(t *testing.T) {
	h := newHarness(t, []laneSpec{{"antigravity", "a", 1, []string{"FAKE_MODE=denied"}}}, nil, Options{}, nil)
	ji := execute(t, h, "bir iş")
	st := ji.Subtasks[0]
	if ji.State != Done || st.Attempts != 2 || !strings.HasSuffix(st.Output, "(denied: run_command: rm -rf build)") {
		t.Fatalf("job %s st = %+v", ji.State, st)
	}
	if got := h.calls(t); len(got) != 2 || !strings.Contains(got[1], "resume=antigravity-a-") {
		t.Errorf("çağrılar = %q", got)
	}
}

func TestAllowedCommandsAreToldToTheAgent(t *testing.T) {
	a, _ := cli.ForProvider("claude")
	p := pool.New()
	p.Add(&pool.Lane{Provider: "claude", Account: "a", Adapter: a, Binary: filepath.Join(testutil.FakeBin(t), "claude"),
		AllowedCommands: []string{"go", "git status"}}, 1)
	br := limits.NewBreaker(limits.BreakerConfig{Cooldown: time.Minute})
	h := harness{o: New(p, nil, br, nil, Options{Priority: []string{"claude"}}, nil)}

	ji := execute(t, h, "bir iş")
	if out := ji.Subtasks[0].Output; !strings.HasSuffix(out, "(allowed: go, git status)") {
		t.Errorf("izinli komut listesi prompt'a girmedi: %q", out)
	}
}

func TestVerifyWaitsForParallelAgents(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "st2-bitti")
	planner := laneSpec{provider: "claude", account: "p", env: []string{
		`FAKE_PLAN={"subtasks":[{"id":"st-1","prompt":"fast","provider":"claude"},{"id":"st-2","prompt":"slow","provider":"codex"}]}`,
	}}
	h := newHarness(t, []laneSpec{
		{"claude", "a", 1, nil},
		{"codex", "a", 1, []string{"FAKE_DELAY_MS=600", "FAKE_TOUCH=" + marker}},
	}, &planner, Options{Verify: "test -f '" + marker + "'"}, nil)

	ji := execute(t, h, "iki paralel iş")
	if ji.State != Done {
		t.Fatalf("job %s: %s", ji.State, ji.Err)
	}
	// st-1 erken biter; doğrulama st-2'nin yarım işi yüzünden kırmızıdır ama suç st-1'e yazılmamalı.
	if s1 := subtask(ji, "st-1"); s1.Attempts != 1 {
		t.Errorf("st-1 başkasının yarım işi yüzünden yeniden denendi: %d deneme", s1.Attempts)
	}
}

func TestStartFailureFailsOverToOtherLane(t *testing.T) {
	bin := testutil.FakeBin(t)
	ca, _ := cli.ForProvider("claude")
	xa, _ := cli.ForProvider("codex")
	p := pool.New()
	p.Add(&pool.Lane{Provider: "claude", Account: "a", Adapter: ca, Binary: filepath.Join(t.TempDir(), "yok")}, 1)
	p.Add(&pool.Lane{Provider: "codex", Account: "a", Adapter: xa, Binary: filepath.Join(bin, "codex")}, 1)
	br := limits.NewBreaker(limits.BreakerConfig{Cooldown: time.Minute})
	h := harness{o: New(p, nil, br, nil, Options{MaxAttempts: 1, Priority: []string{"claude", "codex"}}, nil)}

	ji := execute(t, h, "bir iş")
	st := ji.Subtasks[0]
	if ji.State != Done || st.WorkerID != "codex-a-1" || st.Attempts != 1 {
		t.Fatalf("job %s st = %+v", ji.State, st)
	}
}

func TestPlanPrefixAndEnumerationOverrideWordCount(t *testing.T) {
	planner := laneSpec{provider: "claude", account: "p"}
	lanes := []laneSpec{{"claude", "a", 1, nil}, {"codex", "a", 1, nil}, {"antigravity", "a", 1, nil}}
	h := newHarness(t, lanes, &planner, Options{PlanMinWords: 6}, nil)

	if ji := execute(t, h, "tek: bu görev altı kelimeden uzun ama bölünmesin istiyorum"); len(ji.Subtasks) != 1 ||
		strings.Contains(ji.Task, "tek:") || !strings.HasPrefix(ji.Subtasks[0].Output, "done: bu görev") {
		t.Errorf("tek: öneki = %+v", ji)
	}
	if ji := execute(t, h, "single: bu görev altı kelimeden uzun ama bölünmesin istiyorum"); len(ji.Subtasks) != 1 ||
		strings.Contains(ji.Task, "single:") || !strings.HasPrefix(ji.Subtasks[0].Output, "done: bu görev") {
		t.Errorf("single: öneki = %+v", ji)
	}
	if ji := execute(t, h, "plan: kısa iş"); len(ji.Subtasks) != 3 || ji.Task != "kısa iş" {
		t.Errorf("plan: öneki = %d alt görev, task %q", len(ji.Subtasks), ji.Task)
	}
	if ji := execute(t, h, "(1) testler (2) README"); len(ji.Subtasks) != 3 {
		t.Errorf("numaralı kısa görev planlanmadı: %d alt görev", len(ji.Subtasks))
	}
	if ji := execute(t, h, "kısa iş"); len(ji.Subtasks) != 1 {
		t.Errorf("kısa görev planlandı: %d alt görev", len(ji.Subtasks))
	}
}
