// Package orchestrator görevleri planlar, alt görevleri bağımlılık sırasına göre
// worker'lara dağıtır, limit ve hatalarda başka lane'e kaydırır, sonunda rapor üretir.
package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AhmetcanOgz/multiagent/internal/cli"
	"github.com/AhmetcanOgz/multiagent/internal/limits"
	"github.com/AhmetcanOgz/multiagent/internal/pool"
)

type State string

const (
	Planning     State = "planning"
	Pending      State = "pending"
	Waiting      State = "waiting" // worker bekliyor (hepsi meşgul veya cooldown'da)
	Running      State = "running"
	Synthesizing State = "synthesizing"
	Done         State = "done"
	Failed       State = "failed"
	Skipped      State = "skipped" // bağımlılığı başarısız oldu
	Cancelled    State = "cancelled"
)

func (s State) terminal() bool {
	return s == Done || s == Failed || s == Skipped || s == Cancelled
}

// Subtask planlayıcının ürettiği bir iş parçası.
type Subtask struct {
	ID        string
	Title     string
	Prompt    string
	Provider  string // tercih, "" = herhangi biri
	DependsOn []string

	State    State
	WorkerID string
	Attempts int
	Output   string
	Err      string
	Usage    cli.Usage
	CostUSD  float64
	Started  time.Time
	Ended    time.Time

	inAgent bool // şu an bir CLI turu çalışıyor (doğrulama ve bekleme hariç)
}

// result rapora girecek metin: hata varsa önce o, ardından agent'ın son çıktısı.
func (st *Subtask) result(errPrefix string) string {
	switch {
	case st.Err == "":
		return st.Output
	case st.Output == "":
		return errPrefix + st.Err
	}
	return errPrefix + st.Err + "\n\n" + st.Output
}

// Job kullanıcının verdiği bir görev.
type Job struct {
	ID       string
	Task     string
	State    State
	Subtasks []*Subtask
	Report   string
	Err      string
	Created  time.Time
	Ended    time.Time

	mu      sync.Mutex
	cancel  context.CancelFunc
	done    chan struct{}
	changed chan struct{}

	planMode planMode
}

type planMode int

const (
	planAuto   planMode = iota // kelime sayısı ve görevin biçimine göre karar ver
	planForce                  // "plan:" öneki
	planSingle                 // "single:" öneki (eski adı "tek:")
)

// splitPlanPrefix görevin başındaki "plan:" / "single:" / "tek:" önekini ayırır.
func splitPlanPrefix(task string) (string, planMode) {
	t := strings.TrimSpace(task)
	for prefix, mode := range map[string]planMode{"plan:": planForce, "single:": planSingle, "tek:": planSingle} {
		if len(t) >= len(prefix) && strings.EqualFold(t[:len(prefix)], prefix) {
			return strings.TrimSpace(t[len(prefix):]), mode
		}
	}
	return task, planAuto
}

var enumerated = regexp.MustCompile(`(^|\s)\(?[1-9][.)](\s|$)`)

// looksMultiPart kısa olsa bile birden fazla iş içerdiği belli olan görevler (çok satır, numaralı maddeler).
func looksMultiPart(task string) bool {
	return strings.Contains(strings.TrimSpace(task), "\n") || len(enumerated.FindAllString(task, 2)) > 1
}

// Done job bittiğinde kapanan kanal.
func (j *Job) Done() <-chan struct{} { return j.done }

// Options orchestrator davranışı.
type Options struct {
	Priority      []string          // fallback sırası, örn [claude codex antigravity]
	ProviderNotes map[string]string // planlayıcıya söylenen güçlü yönler
	WorkDir       string
	TaskTimeout   time.Duration // tek deneme için
	MaxAttempts   int
	MaxSubtasks   int
	KeepSession   bool   // worker'lar görevler arası oturumu korusun mu
	Synthesize    bool   // birden fazla alt görev varsa sonda rapor üret
	PlanMinWords  int    // görev bundan az kelimeyse planlayıcı atlanır, 0 = hep planla
	Verbose       bool   // agent'ların araç çağrılarını logla
	Verify        string // her alt görevden sonra harness'ın çalıştırdığı kabuk komutu, "" = yok
}

func (o *Options) defaults() {
	if o.TaskTimeout <= 0 {
		o.TaskTimeout = 30 * time.Minute
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 3
	}
	if o.MaxSubtasks <= 0 {
		o.MaxSubtasks = 8
	}
}

type Orchestrator struct {
	pool    *pool.Pool
	planner *pool.Worker // nil ise görev bölünmez
	breaker *limits.Breaker
	budget  *limits.Budget
	opt     Options
	Log     *LogBuffer

	planMu   sync.Mutex // planlayıcı tek worker, sıralı kullanılır
	verifyMu sync.Mutex // doğrulama komutları aynı anda çalışmaz
	mu       sync.Mutex
	jobs     []*Job
	seq      int
}

func New(p *pool.Pool, planner *pool.Worker, br *limits.Breaker, bud *limits.Budget, opt Options, log *LogBuffer) *Orchestrator {
	opt.defaults()
	if log == nil {
		log = NewLogBuffer(500, nil)
	}
	if bud == nil {
		bud = &limits.Budget{}
	}
	return &Orchestrator{pool: p, planner: planner, breaker: br, budget: bud, opt: opt, Log: log}
}

// Submit görevi arka planda başlatır.
func (o *Orchestrator) Submit(parent context.Context, task string) *Job {
	ctx, cancel := context.WithCancel(parent)
	task, mode := splitPlanPrefix(task)
	o.mu.Lock()
	o.seq++
	j := &Job{
		planMode: mode,
		ID:       fmt.Sprintf("job-%d", o.seq), Task: task, State: Planning, Created: time.Now(),
		cancel: cancel, done: make(chan struct{}), changed: make(chan struct{}, 1),
	}
	o.jobs = append(o.jobs, j)
	o.mu.Unlock()

	go func() {
		defer close(j.done)
		defer cancel()
		o.run(ctx, j)
	}()
	return j
}

// Execute görevi çalıştırır ve bitmesini bekler.
func (o *Orchestrator) Execute(ctx context.Context, task string) JobInfo {
	j := o.Submit(ctx, task)
	<-j.Done()
	return j.Info()
}

// Cancel çalışan bir job'ı iptal eder.
func (o *Orchestrator) Cancel(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, j := range o.jobs {
		if j.ID == id {
			j.cancel()
			return true
		}
	}
	return false
}

func (o *Orchestrator) run(ctx context.Context, j *Job) {
	o.Log.Printf("%s started: %s", j.ID, firstWords(j.Task, 12))

	subtasks, err := o.plan(ctx, j)
	if err != nil {
		o.finish(j, Failed, "", err.Error())
		return
	}
	j.mu.Lock()
	j.Subtasks = subtasks
	j.State = Running
	j.mu.Unlock()
	o.Log.Printf("%s: subtasks: %d", j.ID, len(subtasks))

	o.schedule(ctx, j)

	if ctx.Err() != nil {
		o.finish(j, Cancelled, "", "cancelled")
		return
	}

	j.mu.Lock()
	var failed []string
	var only *Subtask
	for _, st := range j.Subtasks {
		if st.State != Done {
			failed = append(failed, fmt.Sprintf("%s (%s)", st.ID, st.State))
		}
	}
	if len(j.Subtasks) == 1 {
		only = j.Subtasks[0]
	}
	j.mu.Unlock()

	state, errMsg := Done, ""
	if len(failed) > 0 {
		state, errMsg = Failed, "failed subtasks: "+strings.Join(failed, ", ")
	}

	var report string
	switch {
	case only != nil:
		j.mu.Lock()
		report = only.result("")
		j.mu.Unlock()
	case o.opt.Synthesize && o.planner != nil:
		report = o.synthesize(ctx, j)
	default:
		report = o.concatResults(j)
	}
	o.finish(j, state, report, errMsg)
}

func (o *Orchestrator) finish(j *Job, s State, report, errMsg string) {
	j.mu.Lock()
	j.State, j.Report, j.Err, j.Ended = s, report, errMsg, time.Now()
	j.mu.Unlock()
	if errMsg != "" {
		o.Log.Printf("%s %s: %s", j.ID, s, errMsg)
	} else {
		o.Log.Printf("%s %s", j.ID, s)
	}
}

// plan planlayıcıyı çalıştırır; başarısız olursa görevi tek parça olarak döndürür.
func (o *Orchestrator) plan(ctx context.Context, j *Job) ([]*Subtask, error) {
	single := []*Subtask{{ID: "st-1", Title: firstWords(j.Task, 8), Prompt: j.Task, State: Pending}}
	if o.planner == nil {
		return single, nil
	}
	switch {
	case j.planMode == planSingle:
		o.Log.Printf("%s: \"single:\" prefix, planner skipped", j.ID)
		return single, nil
	case j.planMode == planAuto && len(strings.Fields(j.Task)) < o.opt.PlanMinWords && !looksMultiPart(j.Task):
		o.Log.Printf("%s: short task, planner skipped (start with \"plan:\" to force it)", j.ID)
		return single, nil
	}
	if err := o.budget.Check(); err != nil {
		return nil, err
	}

	known := map[string]bool{}
	var notes []string
	for _, p := range o.pool.Providers() {
		known[p] = true
		n := o.opt.ProviderNotes[p]
		if n == "" {
			n = "general coding"
		}
		notes = append(notes, fmt.Sprintf("- %s: %s", p, n))
	}
	prompt := fmt.Sprintf(plannerPrompt, strings.Join(notes, "\n"), o.opt.MaxSubtasks, j.Task)

	res, err := o.runPlanner(ctx, j.ID+"/plan", prompt)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		o.Log.Printf("%s: planner error, running the task as a single piece: %v", j.ID, err)
		return single, nil
	}
	sts, perr := parsePlan(res.Text, known, o.opt.MaxSubtasks)
	if perr != nil {
		o.Log.Printf("%s: invalid plan (%v), running the task as a single piece", j.ID, perr)
		return single, nil
	}
	return sts, nil
}

func (o *Orchestrator) runPlanner(ctx context.Context, label, prompt string) (cli.Result, error) {
	o.planMu.Lock()
	defer o.planMu.Unlock()
	key := o.planner.Lane.Key()
	runCtx, cancel := context.WithTimeout(ctx, o.opt.TaskTimeout)
	defer cancel()
	res, err := o.planner.Run(runCtx, prompt, pool.RunOptions{
		WorkDir:   o.opt.WorkDir,
		TaskLabel: label,
		OnEvent: func(ev cli.Event) {
			if ev.Kind == cli.EventRateLimit {
				o.breaker.ObserveRateLimit(key, ev.RateLimit)
			}
		},
	})
	o.budget.Add(res.CostUSD, res.Usage.Total())
	if ctx.Err() == nil {
		o.breaker.Observe(key, res, err)
	}
	if err == nil && res.IsError {
		err = errors.New(res.ErrMsg)
	}
	return res, err
}

// schedule hazır alt görevleri paralel başlatır, bağımlılıklar bitince sıradakileri açar.
func (o *Orchestrator) schedule(ctx context.Context, j *Job) {
	var wg sync.WaitGroup
	for {
		j.mu.Lock()
		state := map[string]State{}
		for _, st := range j.Subtasks {
			state[st.ID] = st.State
		}
		allDone := true
		for _, st := range j.Subtasks {
			if st.State.terminal() {
				continue
			}
			allDone = false
			if st.State != Pending {
				continue
			}
			ready := true
			for _, d := range st.DependsOn {
				switch state[d] {
				case Done:
				case Failed, Skipped, Cancelled:
					st.State, st.Err = Skipped, "dependency failed: "+d
					state[st.ID] = Skipped
					ready = false
				default:
					ready = false
				}
				if st.State == Skipped {
					break
				}
			}
			if st.State == Skipped {
				o.Log.Printf("%s/%s skipped: %s", j.ID, st.ID, st.Err)
				j.notify()
				continue
			}
			if ready {
				st.State = Waiting
				wg.Add(1)
				go func(st *Subtask) {
					defer wg.Done()
					o.runSubtask(ctx, j, st)
					j.notify()
				}(st)
			}
		}
		j.mu.Unlock()

		if allDone {
			break
		}
		select {
		case <-j.changed:
		case <-ctx.Done():
			wg.Wait()
			j.mu.Lock()
			for _, st := range j.Subtasks {
				if !st.State.terminal() {
					st.State = Cancelled
				}
			}
			j.mu.Unlock()
			return
		}
	}
	wg.Wait()
}

func (j *Job) notify() {
	select {
	case j.changed <- struct{}{}:
	default:
	}
}

const maxRateLimitRetries = 10

const subtaskHeader = `You are one agent in a team working in a shared repository. Other agents may be working in parallel on other parts.
Only do the work described below. When finished, end with a short summary of what you did and any files you changed.

TASK:
`

const verifyFixPrompt = `The harness ran the verification command after your work and it FAILED.
Fix the problem, then end with a short summary of what you did and any files you changed.

COMMAND: %s

VERIFY OUTPUT:
%s`

const verifyRetrySuffix = `

A previous attempt at this task left the repository in a state where the verification command below fails.
Check what is already there, finish the task and make the command pass.

COMMAND: %s

VERIFY OUTPUT:
%s`

// Tek alt görevde sentez adımı yok; agent'ın özeti doğrudan kullanıcıya rapor olur.
const singleSubtaskSuffix = `

Your final summary is shown directly to the user as the report. Write it in the same language as the
user's original request below (keep code, commands and identifiers as they are).

USER'S ORIGINAL REQUEST:
%s`

const deniedPrompt = `Your last turn was aborted because you tried to run a shell command that is not permitted.
You run headless, so nobody can approve it. Continue the task without that command: use your file tools or a
permitted command instead. When finished, end with a short summary of what you did and any files you changed.

DENIED COMMAND: %s`

const deniedRetrySuffix = `

A previous attempt at this task was aborted because it ran a shell command that is not permitted. Do not run it.

DENIED COMMAND: %s`

const commandNote = `

SHELL COMMAND RESTRICTIONS: you run headless and nobody can approve commands. Only shell commands that start with
one of the prefixes below are permitted, and every part of a "&&", ";" or "|" chain must match. Anything else is
rejected and can abort your turn. Use your file tools to read, search and edit files instead.
ALLOWED COMMAND PREFIXES: %s`

func (o *Orchestrator) buildPrompt(j *Job, st *Subtask) string {
	var b strings.Builder
	b.WriteString(subtaskHeader)
	b.WriteString(st.Prompt)
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.Subtasks) == 1 {
		fmt.Fprintf(&b, singleSubtaskSuffix, j.Task)
	}
	if len(st.DependsOn) > 0 {
		b.WriteString("\n\nOUTPUTS OF PREREQUISITE SUBTASKS:\n")
		for _, d := range st.DependsOn {
			for _, x := range j.Subtasks {
				if x.ID == d {
					fmt.Fprintf(&b, "\n### %s: %s\n%s\n", x.ID, x.Title, truncate(x.Output, 6000))
				}
			}
		}
	}
	return b.String()
}

func (o *Orchestrator) runSubtask(ctx context.Context, j *Job, st *Subtask) {
	prompt := o.buildPrompt(j, st)
	label := j.ID + "/" + st.ID
	rateLimited := map[string]bool{} // bu alt görevde limite takılan lane'ler
	broken := map[string]bool{}      // CLI'ı hiç başlatılamayan lane'ler
	var lastErr string
	rlRetries := 0

	// Doğrulama ya da izin reddinde worker bırakılmaz; aynı oturuma followup ile geri dönülür.
	// Oturum sürdürülemezse retryNote asıl prompt'a eklenip yeni worker'a gidilir.
	var held *pool.Worker
	var resume, followup, retryNote string
	defer func() {
		if held != nil {
			o.pool.Release(held)
		}
	}()

	for attempt := 1; attempt <= o.opt.MaxAttempts; {
		if err := o.budget.Check(); err != nil {
			o.setFailed(j, st, err.Error())
			return
		}

		w, sid := held, resume
		held, resume = nil, ""
		if w == nil {
			var err error
			if w, err = o.acquire(ctx, st.Provider, rateLimited, broken); err != nil {
				o.setFailed(j, st, err.Error())
				return
			}
		}
		runPrompt := prompt + retryNote
		if sid != "" {
			runPrompt = followup
		}
		if len(w.Lane.AllowedCommands) > 0 {
			runPrompt += fmt.Sprintf(commandNote, strings.Join(w.Lane.AllowedCommands, ", "))
		}
		key := w.Lane.Key()
		// Acquire Peek ile seçti; probe hakkını burada atomik olarak al.
		if !o.breaker.Allow(key) {
			o.pool.Release(w)
			continue
		}

		j.mu.Lock()
		st.State, st.WorkerID, st.Attempts, st.inAgent = Running, w.ID, attempt, true
		if st.Started.IsZero() {
			st.Started = time.Now()
		}
		j.mu.Unlock()
		o.Log.Printf("%s → %s (attempt %d)", label, w.ID, attempt)

		runCtx, cancel := context.WithTimeout(ctx, o.opt.TaskTimeout)
		res, err := w.Run(runCtx, runPrompt, pool.RunOptions{
			WorkDir:     o.opt.WorkDir,
			KeepSession: o.opt.KeepSession,
			SessionID:   sid,
			TaskLabel:   label,
			OnEvent: func(ev cli.Event) {
				switch ev.Kind {
				case cli.EventRateLimit:
					o.breaker.ObserveRateLimit(key, ev.RateLimit)
				case cli.EventTool:
					if o.opt.Verbose {
						o.Log.Printf("%s %s tool: %s", label, w.ID, ev.Text)
					}
				}
			},
		})
		timedOut := runCtx.Err() == context.DeadlineExceeded
		cancel()
		o.budget.Add(res.CostUSD, res.Usage.Total())

		j.mu.Lock()
		st.inAgent = false
		st.Usage.Add(res.Usage)
		st.CostUSD += res.CostUSD
		j.mu.Unlock()

		if ctx.Err() != nil {
			o.pool.Release(w)
			o.breaker.Abort(key)
			setCancelled(j, st)
			return
		}
		if res.Denied != "" {
			// İzin reddi lane'in sağlığıyla ilgili değil; breaker hata saymasın.
			o.breaker.Observe(key, cli.Result{RateLimit: res.RateLimit}, nil)
			followup = fmt.Sprintf(deniedPrompt, res.Denied)
			retryNote = fmt.Sprintf(deniedRetrySuffix, res.Denied)
			lastErr = "command not permitted: " + res.Denied
			o.Log.Printf("%s command not permitted (%s): %s", label, w.ID, res.Denied)
			if res.SessionID != "" {
				held, resume = w, res.SessionID
			} else {
				o.pool.Release(w)
			}
			attempt++
			continue
		}
		o.breaker.Observe(key, res, err)

		if err == nil && !res.IsError {
			busy := othersInAgent(j, st)
			if o.opt.Verify != "" {
				w.SetActivity("verify", "verify: "+o.opt.Verify)
			}
			out, verr := o.verify(ctx)
			// Kırmızı sonuç başka bir agent'ın yarım işinden olabilir: onlar bitince bir kez daha bak.
			if verr != nil && ctx.Err() == nil && (busy || othersInAgent(j, st)) {
				o.Log.Printf("%s verification failed, waiting for the other running agents", label)
				w.SetActivity("wait", "waiting for other agents")
				waitOthers(ctx, j, st)
				w.SetActivity("verify", "verify: "+o.opt.Verify)
				out, verr = o.verify(ctx)
			}
			if ctx.Err() != nil {
				o.pool.Release(w)
				setCancelled(j, st)
				return
			}
			if verr == nil {
				o.pool.Release(w)
				j.mu.Lock()
				st.State, st.Output, st.Err, st.Ended = Done, res.Text, "", time.Now()
				j.mu.Unlock()
				o.Log.Printf("%s done (%s, %d tokens, %s)", label, w.ID, res.Usage.Total(), res.Duration.Round(time.Second))
				return
			}
			if out == "" {
				out = verr.Error()
			}
			followup = fmt.Sprintf(verifyFixPrompt, o.opt.Verify, out)
			retryNote = fmt.Sprintf(verifyRetrySuffix, o.opt.Verify, out)
			j.mu.Lock()
			st.Output = res.Text
			j.mu.Unlock()
			lastErr = fmt.Sprintf("verification failed (%s): %s", o.opt.Verify, out)
			o.Log.Printf("%s verification failed (%s): %s", label, w.ID, firstWords(out, 20))
			if res.SessionID != "" {
				held, resume = w, res.SessionID
			} else {
				o.pool.Release(w)
			}
			attempt++
			continue
		}
		o.pool.Release(w)

		switch {
		case res.RateLimited():
			rateLimited[key] = true
			lastErr = "rate limit: " + key
		case timedOut:
			lastErr = fmt.Sprintf("timed out (%s)", o.opt.TaskTimeout)
		case res.ErrMsg != "":
			lastErr = res.ErrMsg
		case err != nil:
			lastErr = err.Error()
		default:
			lastErr = "unknown error"
		}
		o.Log.Printf("%s failed on %s: %s", label, w.ID, firstWords(lastErr, 20))
		// Başlatılamayan CLI'ı tekrar denemek anlamsız: deneme harcamadan başka lane'e geç, kalmadıysa bitir.
		if errors.Is(err, cli.ErrNotStarted) {
			broken[key] = true
			if o.allBroken(broken) {
				break
			}
			continue
		}
		// Limit denemelerden yemesin (iş başka hesaba kayıyor), ama sonsuz döngü de olmasın.
		if res.RateLimited() {
			if rlRetries++; rlRetries >= maxRateLimitRetries {
				break
			}
		} else {
			attempt++
		}
	}
	o.setFailed(j, st, lastErr)
}

// verify konfigürasyondaki doğrulama komutunu çalıştırır; komut yoksa başarılı sayılır.
func (o *Orchestrator) verify(ctx context.Context) (string, error) {
	if o.opt.Verify == "" {
		return "", nil
	}
	o.verifyMu.Lock()
	defer o.verifyMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, o.opt.TaskTimeout)
	defer cancel()
	return cli.RunShell(ctx, o.opt.WorkDir, o.opt.Verify)
}

// othersInAgent job'da st dışında CLI turu süren alt görev var mı.
func othersInAgent(j *Job, st *Subtask) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, x := range j.Subtasks {
		if x != st && x.inAgent {
			return true
		}
	}
	return false
}

func waitOthers(ctx context.Context, j *Job, st *Subtask) {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for othersInAgent(j, st) {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func setCancelled(j *Job, st *Subtask) {
	j.mu.Lock()
	st.State, st.Err, st.Ended = Cancelled, "cancelled", time.Now()
	j.mu.Unlock()
}

func (o *Orchestrator) setFailed(j *Job, st *Subtask, msg string) {
	j.mu.Lock()
	st.State, st.Err, st.Ended = Failed, msg, time.Now()
	j.mu.Unlock()
	o.Log.Printf("%s/%s failed: %s", j.ID, st.ID, firstWords(msg, 20))
}

// acquire alt görev için worker bulur. Sıra: tercih edilen provider, sonra öncelik listesi.
// Önce soft limitin altındaki lane'ler denenir. Limite takılmış lane'ler, başka seçenek
// varsa atlanır. Uygun worker yoksa biri boşalana veya cooldown bitene kadar bekler.
func (o *Orchestrator) allBroken(broken map[string]bool) bool {
	for _, w := range o.pool.Workers() {
		if !broken[w.Lane] {
			return false
		}
	}
	return true
}

func (o *Orchestrator) acquire(ctx context.Context, preferred string, avoid, broken map[string]bool) (*pool.Worker, error) {
	order := o.opt.Priority
	if preferred != "" {
		order = append([]string{preferred}, order...)
	}

	// Kaçınılacak lane dışında hiç lane yoksa kaçınmayı bırak (tek hesap durumu).
	allAvoided := len(avoid) > 0
	for _, w := range o.pool.Workers() {
		if !avoid[w.Lane] && !broken[w.Lane] {
			allAvoided = false
			break
		}
	}
	usable := func(l *pool.Lane) bool {
		return !broken[l.Key()] && o.breaker.Peek(l.Key()) && (allAvoided || !avoid[l.Key()])
	}

	cool := func(l *pool.Lane) bool { return usable(l) && !o.breaker.Hot(l.Key()) }
	if w := o.pool.TryAcquire(order, cool); w != nil {
		return w, nil
	}
	if w := o.pool.TryAcquire(order, usable); w != nil {
		return w, nil
	}
	if until := o.earliestReopen(); !until.IsZero() {
		o.Log.Printf("all eligible lanes are busy or in cooldown, earliest at %s", until.Format("15:04:05"))
	}
	return o.pool.Acquire(ctx, order, usable, 2*time.Second)
}

func (o *Orchestrator) earliestReopen() time.Time {
	var t time.Time
	for _, s := range o.breaker.Snapshot() {
		if s.State == limits.Open && (t.IsZero() || s.OpenUntil.Before(t)) {
			t = s.OpenUntil
		}
	}
	return t
}

func (o *Orchestrator) synthesize(ctx context.Context, j *Job) string {
	j.mu.Lock()
	j.State = Synthesizing
	var b strings.Builder
	for _, st := range j.Subtasks {
		fmt.Fprintf(&b, "\n### %s: %s [%s]\n", st.ID, st.Title, st.State)
		b.WriteString(truncate(st.result("ERROR: "), 8000))
		b.WriteString("\n")
	}
	task := j.Task
	j.mu.Unlock()

	res, err := o.runPlanner(ctx, j.ID+"/report", fmt.Sprintf(synthPrompt, task, b.String()))
	if err != nil || res.Text == "" {
		o.Log.Printf("%s: could not write the report, joining the results: %v", j.ID, err)
		return o.concatResults(j)
	}
	return res.Text
}

func (o *Orchestrator) concatResults(j *Job) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	var b strings.Builder
	for _, st := range j.Subtasks {
		fmt.Fprintf(&b, "## %s: %s [%s]\n", st.ID, st.Title, st.State)
		b.WriteString(st.result(""))
		b.WriteString("\n\n")
	}
	return strings.TrimSpace(b.String())
}

// ---- Snapshot (TUI ve headless çıktı için) ----

type SubtaskInfo struct {
	ID, Title, Provider, WorkerID string
	DependsOn                     []string
	State                         State
	Attempts                      int
	Output, Err                   string
	Usage                         cli.Usage
	CostUSD                       float64
	Started, Ended                time.Time
}

type JobInfo struct {
	ID, Task       string
	State          State
	Subtasks       []SubtaskInfo
	Report, Err    string
	Created, Ended time.Time
}

func (j *Job) Info() JobInfo {
	j.mu.Lock()
	defer j.mu.Unlock()
	ji := JobInfo{ID: j.ID, Task: j.Task, State: j.State, Report: j.Report, Err: j.Err, Created: j.Created, Ended: j.Ended}
	for _, st := range j.Subtasks {
		ji.Subtasks = append(ji.Subtasks, SubtaskInfo{
			ID: st.ID, Title: st.Title, Provider: st.Provider, WorkerID: st.WorkerID,
			DependsOn: append([]string(nil), st.DependsOn...), State: st.State, Attempts: st.Attempts,
			Output: st.Output, Err: st.Err, Usage: st.Usage, CostUSD: st.CostUSD, Started: st.Started, Ended: st.Ended,
		})
	}
	return ji
}

type Snapshot struct {
	Workers   []pool.WorkerInfo
	Planner   *pool.WorkerInfo
	Jobs      []JobInfo
	Lanes     []limits.LaneState
	SpentUSD  float64
	Tokens    int
	MaxUSD    float64
	MaxTokens int
}

func (o *Orchestrator) Snapshot() Snapshot {
	s := Snapshot{Workers: o.pool.Workers(), MaxUSD: o.budget.MaxCostUSD, MaxTokens: o.budget.MaxTokens}
	if o.planner != nil {
		pi := o.planner.Info()
		s.Planner = &pi
	}
	s.SpentUSD, s.Tokens = o.budget.Spent()

	o.mu.Lock()
	jobs := append([]*Job(nil), o.jobs...)
	o.mu.Unlock()
	for _, j := range jobs {
		s.Jobs = append(s.Jobs, j.Info())
	}

	// Lane'leri, henüz hiç gözlem olmasa da listele.
	snap := o.breaker.Snapshot()
	seen := map[string]bool{}
	add := func(key string) {
		if seen[key] {
			return
		}
		seen[key] = true
		ls, ok := snap[key]
		if !ok {
			ls = limits.LaneState{Key: key, State: limits.Closed}
		}
		s.Lanes = append(s.Lanes, ls)
	}
	for _, w := range s.Workers {
		add(w.Lane)
	}
	if s.Planner != nil {
		add(s.Planner.Lane)
	}
	sort.Slice(s.Lanes, func(a, b int) bool { return s.Lanes[a].Key < s.Lanes[b].Key })
	return s
}
