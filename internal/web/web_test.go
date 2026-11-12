package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AhmetcanOgz/multiagent/internal/cli"
	"github.com/AhmetcanOgz/multiagent/internal/limits"
	"github.com/AhmetcanOgz/multiagent/internal/orchestrator"
	"github.com/AhmetcanOgz/multiagent/internal/pool"
	"github.com/AhmetcanOgz/multiagent/internal/testutil"
)

func TestStateAndPage(t *testing.T) {
	p := pool.New()
	p.Add(&pool.Lane{Provider: "codex", Account: "a", Adapter: cli.Codex{}, Binary: filepath.Join(testutil.FakeBin(t), "codex")}, 2)
	o := orchestrator.New(p, nil, limits.NewBreaker(limits.BreakerConfig{}), nil, orchestrator.Options{}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	o.Execute(ctx, "bir iş")

	srv := httptest.NewServer(Handler(o, "/repo"))
	defer srv.Close()

	res, err := http.Get(srv.URL + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var st State
	if err := json.NewDecoder(res.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if len(st.Workers) != 2 || st.Workers[0].ID != "codex-a-1" || st.WorkDir != "/repo" {
		t.Errorf("state = %+v", st)
	}
	if len(st.Jobs) != 1 || st.Jobs[0].State != orchestrator.Done || len(st.Log) == 0 {
		t.Errorf("jobs/log = %+v / %d", st.Jobs, len(st.Log))
	}

	page, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer page.Body.Close()
	body, err := io.ReadAll(page.Body)
	if err != nil {
		t.Fatal(err)
	}
	if page.StatusCode != 200 || !strings.Contains(string(body), "<canvas") {
		t.Errorf("sayfa = %d, canvas yok", page.StatusCode)
	}
	if nf, _ := http.Get(srv.URL + "/yok"); nf.StatusCode != 404 {
		t.Errorf("bilinmeyen yol = %d", nf.StatusCode)
	}
}
